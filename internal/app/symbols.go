package app

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/plasticfiresam/nuka-chau/internal/lsp"
)

// Positions stay in LSP units (zero-based UTF-16); no byte-offset conversion.
type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

func (p position) compare(q position) int {
	if p.Line != q.Line {
		return cmp.Compare(p.Line, q.Line)
	}
	return cmp.Compare(p.Character, q.Character)
}

type span struct{ Start, End position }

func (r span) contains(p position) bool {
	return r.Start.compare(p) <= 0 && p.compare(r.End) < 0
}

type symbol struct {
	Name           string
	Kind           int
	Range          span
	SelectionRange span
	Children       []symbol
	path           string
}

// A closure, callback or local initializer belongs to the enclosing function.
// A class member, in contrast, is independently referenceable by its callers.
func (a *adapter) declarations(raw []symbol, path, prefix string) []symbol {
	kept := raw[:0]
	// Bundled parsers already exclude imports. TSC's outline convention
	// would discard a real destructured binding whose range ends at its name.
	var rule outlineRule
	if !a.bundledAST {
		rule = outlines[a.Languages[filepath.Ext(path)]]
	}
	for _, s := range raw {
		if rule != nil && !rule(prefix, &s) {
			continue
		}
		s.path = path
		s.Name = prefix + s.Name
		switch s.Kind {
		case 2, 3, 5, 10, 11: // module, namespace, class, enum, interface
			s.Children = a.declarations(s.Children, path, s.Name+".")
		default:
			s.Children = nil
		}
		kept = append(kept, s)
	}
	return kept
}

func owner(symbols []symbol, p position) *symbol {
	for i := range symbols {
		s := &symbols[i]
		if s.Range.contains(p) {
			if child := owner(s.Children, p); child != nil {
				return child
			}
			return s
		}
	}
	return nil
}

type lspIndex struct {
	root   string
	lang   *adapter
	lsp    *lsp.Client
	opened map[string]int
	docs   map[string][]symbol
	refs   map[*symbol]uses
}

func (w *lspIndex) close() { w.lsp.Close() }

func openLSP(ctx context.Context, root string, lang *adapter, overlay map[string]string) (sourceIndex, error) {
	ls, err := lsp.Start(ctx, root, lsp.Config{
		Name: lang.Name, Command: lang.Command, Args: lang.Args,
		Options: lang.Options, IndexProgressToken: lang.IndexProgressToken,
	})
	if err != nil {
		return nil, err
	}
	w := &lspIndex{root, lang, ls, make(map[string]int), make(map[string][]symbol), make(map[*symbol]uses)}
	for path, text := range overlay {
		if err := w.open(path, text); err != nil {
			ls.Stop()
			return nil, err
		}
	}
	// Without a project config the server has no list of potential importers.
	// Feed the inferred project its documents, but never scan installed packages.
	if lang.bundledAST || !lang.configured(root) {
		err := walkSources(root, lang.skipDir, func(path string) error {
			if lang.localSource(path) {
				return w.ensureOpen(path)
			}
			return nil
		})
		if err != nil {
			ls.Stop()
			return nil, err
		}
	}
	return w, nil
}

func (w *lspIndex) uri(path string) string {
	return lsp.FileURI(filepath.Join(w.root, path))
}

func (w *lspIndex) open(path, text string) error {
	w.opened[path] = 1
	return w.lsp.Notify("textDocument/didOpen", object{"textDocument": object{
		"uri": w.uri(path), "languageId": w.lang.Languages[filepath.Ext(path)], "version": 1, "text": text,
	}})
}

// A previously opened baseline document already contains the immutable
// version. A closed file may have just changed on disk: overlay it before
// asking the server for any more references.
func (w *lspIndex) pin(path, text string) error {
	if w.opened[path] != 0 {
		return nil
	}
	clear(w.refs)
	return w.open(path, text)
}

func (w *lspIndex) ensureOpen(path string) error {
	if w.opened[path] != 0 {
		return nil
	}
	data, err := readSource(w.root, path)
	if err != nil {
		return err
	}
	return w.open(path, string(data))
}

func (w *lspIndex) symbols(path string) ([]symbol, error) {
	if doc, ok := w.docs[path]; ok {
		return doc, nil
	}
	if err := w.ensureOpen(path); err != nil {
		return nil, err
	}
	var raw []symbol
	if err := w.lsp.Call("textDocument/documentSymbol", object{"textDocument": object{"uri": w.uri(path)}}, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	doc := w.lang.declarations(raw, path, "")
	w.docs[path] = doc
	return doc, nil
}

type reference struct {
	URI   string
	Range span
	path  string
}

type uses struct {
	locations []reference
	via       string
	kind      string
}

func (w *lspIndex) references(s *symbol) (uses, error) {
	if cached, ok := w.refs[s]; ok {
		return cached, nil
	}
	subject := s
	via := ""
	for _, name := range w.lang.frameworks {
		rule := frameworks[name]
		if rule.language != w.lang.Languages[filepath.Ext(s.path)] {
			continue
		}
		receiver, err := rule.dispatch(w, s)
		if err != nil {
			return uses{}, fmt.Errorf("%s#%s: %w", s.path, s.Name, err)
		}
		if receiver != nil {
			subject, via = receiver, name
			break
		}
	}
	refs, ok := w.refs[subject]
	if !ok {
		locations, err := w.findReferences(subject)
		if err != nil {
			return uses{}, err
		}
		refs = uses{locations: locations, kind: "reference"}
		w.refs[subject] = refs
	}
	if via != "" {
		refs.kind, refs.via = "framework", via
	}
	w.refs[s] = refs
	return refs, nil
}

func (w *lspIndex) localPath(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Host != "" {
		return "", false
	}
	path, err := filepath.Rel(w.root, filepath.FromSlash(u.Path))
	path = filepath.ToSlash(path)
	return path, err == nil && w.lang.localSource(path)
}

func (w *lspIndex) findReferences(s *symbol) ([]reference, error) {
	return w.referencesAt(s.path, s.SelectionRange, s.Name)
}

func (w *lspIndex) referencesAt(path string, selection span, name string) ([]reference, error) {
	if err := w.lsp.WaitForIndex(); err != nil {
		return nil, fmt.Errorf("%s: waiting for index: %w", w.lang.Name, err)
	}
	var refs []reference
	err := w.lsp.Call("textDocument/references", object{
		"textDocument": object{"uri": w.uri(path)}, "position": selection.Start,
		"context": object{"includeDeclaration": true},
	}, &refs)
	if err != nil {
		return nil, fmt.Errorf("%s#%s: %w", path, name, err)
	}
	local := refs[:0]
	for _, ref := range refs {
		var ok bool
		ref.path, ok = w.localPath(ref.URI)
		if !ok || (ref.path == path && selection.contains(ref.Range.Start)) {
			continue
		}
		local = append(local, ref)
	}
	slices.SortFunc(local, func(a, b reference) int {
		if a.path != b.path {
			return strings.Compare(a.path, b.path)
		}
		return a.Range.Start.compare(b.Range.Start)
	})
	return local, nil
}

// An incoming reference can be added in any file, but only changed documents
// need a fresh outline. Keep the server's incremental project graph alive.
func (w *lspIndex) refresh(paths map[string]bool) error {
	if len(paths) == 0 {
		return nil
	}
	clear(w.refs)
	var events []object
	for path := range paths {
		delete(w.docs, path)
		data, err := readSource(w.root, path)
		doc := object{"uri": w.uri(path)}
		kind := 2 // Changed
		switch {
		case os.IsNotExist(err):
			kind = 3
			if w.opened[path] != 0 {
				err = w.lsp.Notify("textDocument/didClose", object{"textDocument": doc})
				delete(w.opened, path)
			} else {
				err = nil
			}
		case err != nil:
			return err
		case w.opened[path] == 0:
			kind = 1
			err = w.open(path, string(data))
		default:
			w.opened[path]++
			doc["version"] = w.opened[path]
			err = w.lsp.Notify("textDocument/didChange", object{
				"textDocument": doc, "contentChanges": []object{{"text": string(data)}},
			})
		}
		if err != nil {
			return err
		}
		events = append(events, object{"uri": w.uri(path), "type": kind})
	}
	return w.lsp.Notify("workspace/didChangeWatchedFiles", object{"changes": events})
}
