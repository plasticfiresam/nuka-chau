package app

import (
	"context"
	"fmt"

	"github.com/plasticfiresam/nuka-chau/internal/index"
)

const (
	lspOutlineSpace   = "lsp.outlines.v1"
	lspReferenceSpace = "lsp.references.v1"
)

type cachedLSP struct {
	immutableIndex
	ctx     context.Context
	root    string
	lang    *adapter
	overlay map[string]string
	db      *index.Bucket
	lsp     *lspIndex
	openErr error
	docs    map[string][]symbol
	refs    map[*symbol]uses
}

// LSP outlines are not necessarily syntactic: a custom server can change an
// unchanged document's declarations when another document changes. Neither
// outlines nor framework dispatch results are safe across such a change.
func openLSPCache(ctx context.Context, root string, a *adapter, overlay map[string]string, db *index.Bucket, batch sourceBatch) (*cachedLSP, error) {
	if len(batch.changed) != 0 || len(batch.removed) != 0 {
		for _, space := range [...]string{lspOutlineSpace, lspReferenceSpace} {
			if err := db.Clear(space); err != nil {
				return nil, fmt.Errorf("invalidate %s: %w", space, err)
			}
		}
	}
	return &cachedLSP{
		ctx: ctx, root: root, lang: a, overlay: overlay, db: db,
		docs: make(map[string][]symbol), refs: make(map[*symbol]uses),
	}, nil
}

func (w *cachedLSP) server() (*lspIndex, error) {
	if w.lsp != nil || w.openErr != nil {
		return w.lsp, w.openErr
	}
	idx, err := w.lang.open(w.ctx, w.root, w.lang, w.overlay)
	if err != nil {
		w.openErr = err
		return nil, err
	}
	ls, ok := idx.(*lspIndex)
	if !ok {
		idx.close()
		w.openErr = fmt.Errorf("%s: index factory did not return an LSP index", w.lang.Name)
		return nil, w.openErr
	}
	// Flutter dispatch reads docs directly and returns pointers into them.
	// Share the actual slices, not copies or a second decoded outline.
	for path, doc := range ls.docs {
		if _, ok := w.docs[path]; !ok {
			w.docs[path] = doc
		}
	}
	for s, refs := range w.refs {
		ls.refs[s] = refs
	}
	ls.docs = w.docs
	w.lsp = ls
	return ls, nil
}

func (w *cachedLSP) close() {
	if w.lsp != nil {
		w.lsp.close()
	}
}

func (w *cachedLSP) symbols(path string) ([]symbol, error) {
	if doc, ok := w.docs[path]; ok {
		return doc, nil
	}
	var saved []lspCacheSymbol
	found, err := w.db.Get(lspOutlineSpace, path, &saved)
	if err != nil {
		return nil, fmt.Errorf("%s: load LSP outline: %w", path, err)
	}
	if found {
		doc := decodeLSPSymbols(saved)
		w.docs[path] = doc
		return doc, nil
	}
	ls, err := w.server()
	if err != nil {
		return nil, err
	}
	doc, err := ls.symbols(path)
	if err != nil {
		return nil, err
	}
	if err := w.db.Put(lspOutlineSpace, path, encodeLSPSymbols(doc)); err != nil {
		return nil, fmt.Errorf("%s: save LSP outline: %w", path, err)
	}
	return doc, nil
}

func (w *cachedLSP) references(s *symbol) (uses, error) {
	if refs, ok := w.refs[s]; ok {
		return refs, nil
	}
	// Quoting both strings keeps overloaded names and arbitrary custom-server
	// names distinct even when they contain separators or control characters.
	selection := s.SelectionRange
	key := fmt.Sprintf("%q/%q/%d:%d-%d:%d", s.path, s.Name,
		selection.Start.Line, selection.Start.Character, selection.End.Line, selection.End.Character)
	var saved lspCacheUses
	found, err := w.db.Get(lspReferenceSpace, key, &saved)
	if err != nil {
		return uses{}, fmt.Errorf("%s#%s: load LSP references: %w", s.path, s.Name, err)
	}
	if found {
		refs := saved.decode()
		w.refs[s] = refs
		if w.lsp != nil {
			w.lsp.refs[s] = refs
		}
		return refs, nil
	}
	ls, err := w.server()
	if err != nil {
		return uses{}, err
	}
	// A disk hit populated docs, not the new server's open documents.
	if err := ls.ensureOpen(s.path); err != nil {
		return uses{}, err
	}
	refs, err := ls.references(s)
	if err != nil {
		return uses{}, err
	}
	if err := w.db.Put(lspReferenceSpace, key, encodeLSPUses(refs)); err != nil {
		return uses{}, fmt.Errorf("%s#%s: save LSP references: %w", s.path, s.Name, err)
	}
	w.refs[s] = refs
	return refs, nil
}

// Explicit records retain the unexported local paths that encoding/json would
// otherwise silently discard. Positions remain zero-based UTF-16 LSP units.
type lspCacheSpan [4]int

func encodeLSPSpan(r span) lspCacheSpan {
	return lspCacheSpan{r.Start.Line, r.Start.Character, r.End.Line, r.End.Character}
}

func (r lspCacheSpan) decode() span {
	return span{Start: position{Line: r[0], Character: r[1]}, End: position{Line: r[2], Character: r[3]}}
}

type lspCacheSymbol struct {
	Name      string           `json:"n"`
	Path      string           `json:"p"`
	Kind      int              `json:"k"`
	Range     lspCacheSpan     `json:"r"`
	Selection lspCacheSpan     `json:"s"`
	Children  []lspCacheSymbol `json:"c,omitempty"`
}

func encodeLSPSymbols(doc []symbol) []lspCacheSymbol {
	if doc == nil {
		return nil
	}
	saved := make([]lspCacheSymbol, len(doc))
	for i := range doc {
		s := &doc[i]
		saved[i] = lspCacheSymbol{
			Name: s.Name, Path: s.path, Kind: s.Kind,
			Range: encodeLSPSpan(s.Range), Selection: encodeLSPSpan(s.SelectionRange),
			Children: encodeLSPSymbols(s.Children),
		}
	}
	return saved
}

func decodeLSPSymbols(saved []lspCacheSymbol) []symbol {
	if saved == nil {
		return nil
	}
	doc := make([]symbol, len(saved))
	for i := range saved {
		s := &saved[i]
		doc[i] = symbol{
			Name: s.Name, path: s.Path, Kind: s.Kind,
			Range: s.Range.decode(), SelectionRange: s.Selection.decode(),
			Children: decodeLSPSymbols(s.Children),
		}
	}
	return doc
}

type lspCacheReference struct {
	URI   string       `json:"u,omitempty"`
	Path  string       `json:"p"`
	Range lspCacheSpan `json:"r"`
}

type lspCacheUses struct {
	Locations []lspCacheReference `json:"l"`
	Via       string              `json:"v,omitempty"`
	Kind      string              `json:"k,omitempty"`
}

func encodeLSPUses(refs uses) lspCacheUses {
	saved := lspCacheUses{Via: refs.via, Kind: refs.kind}
	if refs.locations != nil {
		saved.Locations = make([]lspCacheReference, len(refs.locations))
		for i := range refs.locations {
			r := &refs.locations[i]
			saved.Locations[i] = lspCacheReference{URI: r.URI, Path: r.path, Range: encodeLSPSpan(r.Range)}
		}
	}
	return saved
}

func (saved lspCacheUses) decode() uses {
	refs := uses{via: saved.Via, kind: saved.Kind}
	if saved.Locations != nil {
		refs.locations = make([]reference, len(saved.Locations))
		for i := range saved.Locations {
			r := &saved.Locations[i]
			refs.locations[i] = reference{URI: r.URI, path: r.Path, Range: r.Range.decode()}
		}
	}
	return refs
}
