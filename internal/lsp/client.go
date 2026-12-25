// Package lsp provides a synchronous stdio Language Server Protocol client.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type object map[string]any

// Config describes a language server process and its initialization options.
type Config struct {
	Name, Command      string
	Args               []string
	Options            map[string]any
	IndexProgressToken string
}

// Client exchanges LSP messages with one server process.
// Calls must be serialized: only one request may be outstanding at a time.
// Server-to-client requests are serviced while receiving messages.
type Client struct {
	cmd        *exec.Cmd
	in         io.WriteCloser
	out        *bufio.Reader
	folder     object
	id         int
	extensions map[string]json.RawMessage
	indexToken string
	indexing   bool
}

// FileURI returns a file URI for path.
func FileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

// Start launches and initializes a language server rooted at root.
func Start(ctx context.Context, root string, cfg Config) (*Client, error) {
	cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: %w", cfg.Name, err)
	}
	folder := object{"uri": FileURI(root), "name": filepath.Base(root)}
	s := &Client{cmd: cmd, in: in, out: bufio.NewReader(out), folder: folder, indexToken: cfg.IndexProgressToken}
	capabilities := object{
		"workspace":    object{"workspaceFolders": true, "configuration": true},
		"textDocument": object{"documentSymbol": object{"hierarchicalDocumentSymbolSupport": true}},
	}
	if s.indexToken != "" {
		capabilities["window"] = object{"workDoneProgress": true}
	}
	params := object{
		"processId": os.Getpid(), "rootUri": FileURI(root), "workspaceFolders": []object{folder},
		"capabilities": capabilities, "initializationOptions": cfg.Options,
	}
	var init struct {
		Capabilities struct {
			Experimental struct {
				TextDocument map[string]json.RawMessage
			}
		}
	}
	if err := s.Call("initialize", params, &init); err != nil {
		s.Stop()
		return nil, fmt.Errorf("cannot initialize %s (%s): %w", cfg.Name, cfg.Command, err)
	}
	s.extensions = init.Capabilities.Experimental.TextDocument
	if err := s.Notify("initialized", object{}); err != nil {
		s.Stop()
		return nil, err
	}
	return s, nil
}

// Stop kills the server process and waits for it to exit.
func (s *Client) Stop() {
	s.in.Close()
	s.cmd.Process.Kill()
	s.cmd.Wait()
}

// Close shuts down the server, killing it if the shutdown exchange fails.
func (s *Client) Close() {
	if err := s.Call("shutdown", nil, nil); err != nil || s.Notify("exit", nil) != nil {
		s.Stop()
		return
	}
	s.in.Close()
	s.cmd.Wait()
}

// HasExtension reports whether the server advertises a text document extension.
func (s *Client) HasExtension(name string) bool {
	return s.extensions[name] != nil
}

func (s *Client) send(message object) error {
	message["jsonrpc"] = "2.0"
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.in, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
		return err
	}
	_, err = s.in.Write(data)
	return err
}

// Notify sends a notification without waiting for a response.
func (s *Client) Notify(method string, params map[string]any) error {
	return s.send(object{"method": method, "params": params})
}

type message struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
	Result json.RawMessage
	Error  *struct {
		Code    int
		Message string
	}
}

func (s *Client) read() (message, error) {
	var m message
	size := 0
	for {
		line, err := s.out.ReadString('\n')
		if err != nil {
			return m, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		key, value, _ := strings.Cut(line, ":")
		if strings.EqualFold(key, "Content-Length") {
			size, err = strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return m, err
			}
		}
	}
	if size <= 0 {
		return m, fmt.Errorf("invalid LSP message length: %d", size)
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(s.out, data); err != nil {
		return m, err
	}
	err := json.Unmarshal(data, &m)
	return m, err
}

func (s *Client) reply(m message) error {
	response := object{"id": m.ID}
	switch m.Method {
	case "workspace/configuration":
		var p struct{ Items []json.RawMessage }
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return err
		}
		response["result"] = make([]any, len(p.Items))
	case "workspace/workspaceFolders":
		response["result"] = []object{s.folder}
	case "client/registerCapability", "client/unregisterCapability", "window/workDoneProgress/create":
		response["result"] = nil
	default:
		response["error"] = object{"code": -32601, "message": "Unsupported method: " + m.Method}
	}
	return s.send(response)
}

// Service server requests even while waiting for an index. A client that just
// waits for the progress notification can deadlock on workspace/configuration.
func (s *Client) receive() (message, error) {
	m, err := s.read()
	if err != nil {
		return m, err
	}
	if m.ID != nil && m.Method != "" {
		return message{}, s.reply(m)
	}
	if s.indexToken != "" && m.Method == "$/progress" {
		var progress struct {
			Token any
			Value struct{ Kind string }
		}
		if err := json.Unmarshal(m.Params, &progress); err == nil && progress.Token == s.indexToken {
			switch progress.Value.Kind {
			case "begin":
				s.indexing = true
			case "end":
				s.indexing = false
			}
		}
	}
	return m, nil
}

// WaitForIndex waits only for an indexing job whose begin event was received.
// A server without progress support, or a warm index, needs no extra round-trip.
func (s *Client) WaitForIndex() error {
	for s.indexing {
		m, err := s.receive()
		if err != nil {
			return err
		}
		if m.ID != nil {
			return fmt.Errorf("unexpected response %s while indexing", m.ID)
		}
	}
	return nil
}

// Call sends a request and decodes its response into result, unless result is nil.
func (s *Client) Call(method string, params map[string]any, result any) error {
	s.id++
	if err := s.send(object{"id": s.id, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		m, err := s.receive()
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		if m.ID == nil {
			continue
		}
		if string(m.ID) != strconv.Itoa(s.id) {
			return fmt.Errorf("%s: unexpected response id %s", method, m.ID)
		}
		if m.Error != nil {
			return fmt.Errorf("%s: %d: %s", method, m.Error.Code, m.Error.Message)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(m.Result, result)
	}
}
