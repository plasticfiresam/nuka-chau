package app

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

//go:embed web/*
var web embed.FS

func (s *session) catalog() ([]string, error) {
	files := []string{}
	for _, p := range s.plan.projects {
		add := func(path string) error {
			if p.route(path) != nil {
				files = append(files, p.prefix+path)
			}
			return nil
		}
		data, err := git(s.ctx, p.root, nil, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
		if err != nil {
			if err := walkSources(p.root, p.skipDir, add); err != nil {
				return nil, err
			}
		} else {
			for _, path := range bytes.Split(data, []byte{0}) {
				add(string(path))
			}
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

func (s *session) listSymbols(w http.ResponseWriter, r *http.Request) {
	path := filepath.ToSlash(filepath.Clean(r.URL.Query().Get("file")))
	if !s.plan.accepts(path) {
		http.Error(w, "Unsupported source path", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.live.symbols(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	symbols := []impact.Step{}
	for _, sym := range (target{path: path}).matches(doc, nil) {
		symbols = append(symbols, impact.Step{Path: path, Line: sym.SelectionRange.Start.Line + 1, Symbol: sym.Name})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(symbols)
}

func (s *session) snapshot(from []string, depth int, live bool) (report, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watchErr != nil {
		return report{Error: s.watchErr.Error()}, s.updated
	}
	result, err := s.analyze(from, depth)
	if err != nil {
		result.Error = err.Error()
	}
	if live {
		result.Latency = time.Since(s.lastChanged).Milliseconds()
	}
	return result, s.updated
}

func (s *session) stream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	depth, err := parseDepth(q.Get("depth"))
	if err != nil {
		http.Error(w, "Invalid depth", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	ctrl := http.NewResponseController(w)
	live := false
	for {
		result, changed := s.snapshot(q["from"], depth, live)
		data, err := json.Marshal(result)
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil || ctrl.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
			live = true
		}
	}
}

func (s *session) serveContext(w http.ResponseWriter, r *http.Request, depth int) {
	params := r.URL.Query()
	q := contextQuery{limit: defaultLimit, focus: params.Get("focus")}
	var err error
	if params.Has("depth") {
		depth, err = parseDepth(params.Get("depth"))
	}
	if err == nil && params.Has("limit") {
		q.limit, err = strconv.Atoi(params.Get("limit"))
	}
	if err == nil && params.Has("expand") {
		q.expand, err = strconv.ParseBool(params.Get("expand"))
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	b, err := s.context(params["from"], depth, q)
	s.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(b)
}

func (s *session) handler(from []string, depth int) http.Handler {
	assets, _ := fs.Sub(web, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServer(http.FS(assets)))
	mux.HandleFunc("GET /api/events", s.stream)
	mux.HandleFunc("GET /api/context", func(w http.ResponseWriter, r *http.Request) { s.serveContext(w, r, depth) })
	mux.HandleFunc("GET /api/symbols", s.listSymbols)
	mux.HandleFunc("GET /api/project", func(w http.ResponseWriter, r *http.Request) {
		files, err := s.catalog()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var limit any = depth
		if depth == allDepth {
			limit = "all"
		}
		json.NewEncoder(w).Encode(object{
			"name": s.plan.name, "adapter": s.plan.names(), "base": s.base,
			"qualified": s.plan.projects[0].prefix != "",
			"depth":     limit, "from": from, "files": files,
		})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		if (host != "127.0.0.1" && host != "localhost") || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "Local use only", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func (s *session) serve(port int, from []string, depth int, out io.Writer) error {
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	defer ln.Close()
	watcher, err := s.watch()
	if err != nil {
		return err
	}
	defer watcher.Close()
	srv := &http.Server{
		Handler: s.handler(from, depth), ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context { return s.ctx },
	}
	fmt.Fprintf(out, "Nuka Chau  http://%s  watching %s\n", ln.Addr(), s.plan.name)
	go func() {
		<-s.ctx.Done()
		srv.Close()
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
