package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type object map[string]any

// A source index owns one project's local paths and stable declaration pointers
// until refresh. The graph, not the index, owns project-qualified paths.
type sourceIndex interface {
	symbols(path string) ([]symbol, error)
	references(*symbol) (uses, error)
	refresh(paths map[string]bool) error
	pin(path, text string) error
	close()
}

type indexFactory func(context.Context, string, *adapter, map[string]string) (sourceIndex, error)
type outlineRule func(prefix string, s *symbol) bool

type frameworkRule struct {
	language string
	dispatch func(*lspIndex, *symbol) (*symbol, error)
}

// Built-ins and trusted, explicitly selected LSP JSON files use the same path.
var languages = map[string]func(string) *adapter{
	"ts": typescriptAdapter, "typescript": typescriptAdapter,
	"dart": dartAdapter, "flutter": dartAdapter,
	"php": phpAdapter, "react-native": reactNativeAdapter, "nuxt": nuxtAdapter,
}

var outlines = map[string]outlineRule{
	"typescript": tsDeclaration, "typescriptreact": tsDeclaration,
	"javascript": tsDeclaration, "javascriptreact": tsDeclaration,
	"dart": dartDeclaration,
}

var frameworks = map[string]frameworkRule{
	"flutter": {language: "dart", dispatch: flutterReceiver},
}

type adapter struct {
	bundledAST         bool
	nestedConfig       bool
	constructorFlow    bool
	Name               string            `json:"name"`
	Command            string            `json:"command"`
	Args               []string          `json:"args"`
	Languages          map[string]string `json:"languages"`
	ProjectFiles       []string          `json:"projectFiles"`
	Options            object            `json:"initializationOptions"`
	Exclude            []string          `json:"exclude"`
	ConfigDirs         []string          `json:"configDirs"`
	IndexProgressToken string            `json:"indexProgressToken"`
	open               indexFactory
	frameworks         []string
}

func decodeConfig(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one JSON document")
	}
	return nil
}

func loadAdapter(name, root, configDir string) (*adapter, error) {
	if name == "" {
		name = "ts"
		if info, err := os.Stat(filepath.Join(root, "pubspec.yaml")); err == nil && info.Mode().IsRegular() {
			name = "dart"
		}
	}
	var a *adapter
	if factory := languages[name]; factory != nil {
		a = factory(root)
	} else {
		data, err := os.ReadFile(resolvePath(configDir, name))
		if err != nil {
			return nil, err
		}
		a = new(adapter)
		if err := decodeConfig(data, a); err != nil {
			return nil, fmt.Errorf("adapter %s: %w", name, err)
		}
	}
	if a.open == nil {
		if a.Command == "" {
			return nil, fmt.Errorf("LSP adapter requires a command")
		}
		a.open = openLSP
	}
	if a.Name == "" || len(a.Languages) == 0 {
		return nil, fmt.Errorf("adapter needs name and languages")
	}
	for ext, id := range a.Languages {
		if !strings.HasPrefix(ext, ".") || id == "" || strings.ContainsAny(ext, "/*?[]") {
			return nil, fmt.Errorf("invalid language mapping %q: %q", ext, id)
		}
	}
	return a, nil
}

func (a *adapter) supports(id string) bool {
	for _, language := range a.Languages {
		if language == id {
			return true
		}
	}
	return false
}

func (a *adapter) configured(root string) bool {
	for _, name := range a.ProjectFiles {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			return true
		}
	}
	if !a.nestedConfig {
		return false
	}
	// A mobile workspace can have its only tsconfig in a nested package.
	// If discovery fails, let openLSP fall back to loading documents.
	found := false
	_ = walkSources(root, a.skipDir, func(path string) error {
		if slices.Contains(a.ProjectFiles, filepath.Base(path)) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func (a *adapter) localSource(path string) bool {
	if !filepath.IsLocal(path) || a.Languages[filepath.Ext(path)] == "" {
		return false
	}
	for {
		dir, rest, more := strings.Cut(path, "/")
		if !more {
			return true
		}
		if a.skipDir(dir) {
			return false
		}
		path = rest
	}
}

func readSource(root, path string) ([]byte, error) {
	full, err := filepath.EvalSymlinks(filepath.Join(root, path))
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, full)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("outside project: %s", path)
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	return os.ReadFile(full)
}

func skipDir(name string) bool {
	switch name {
	case ".git", "node_modules", ".venv", "__pycache__", "build", "dist", "coverage", ".next", ".yarn":
		return true
	}
	return false
}

func walkSources(root string, skip func(string) bool, visit func(string) error) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && skip(d.Name()) {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			return visit(filepath.ToSlash(rel))
		}
		return nil
	})
}

func (a *adapter) skipDir(name string) bool {
	return skipDir(name) || slices.Contains(a.Exclude, name) || slices.Contains(a.ConfigDirs, name)
}
