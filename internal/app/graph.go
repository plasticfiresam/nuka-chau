package app

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

// Each snapshot has independent indexes. Provider caches never retain pointers
// to declarations in a different project or revision.
type graph struct {
	cache   *indexCache
	ctx     context.Context
	layout  *layout
	indexes map[*adapter]sourceIndex
	overlay map[*adapter]map[string]string
}

func newGraph(ctx context.Context, l *layout) *graph {
	return &graph{ctx: ctx, layout: l, indexes: make(map[*adapter]sourceIndex), overlay: make(map[*adapter]map[string]string)}
}

func (g *graph) close() {
	for a, idx := range g.indexes {
		idx.close()
		delete(g.indexes, a)
	}
}

// Dirty paths can change on every save. The baseline tree cannot. Extend
// that snapshot lazily instead of starting another LSP for each new path.
func (g *graph) pin(p *projectRoot, c *changes) error {
	pending := changes{blobs: c.blobs, pinned: c.pinned}
	for _, path := range c.paths {
		if _, pinned := g.overlay[p.route(path)][path]; !pinned {
			pending.paths = append(pending.paths, path)
		}
	}
	if len(pending.paths) == 0 {
		return nil
	}
	files, err := pending.overlay(g.ctx, p.root)
	if err != nil {
		return err
	}
	for path, text := range files {
		a := p.route(path)
		if idx := g.indexes[a]; idx != nil {
			if err := idx.pin(path, text); err != nil {
				return err
			}
		}
		if g.overlay[a] == nil {
			g.overlay[a] = make(map[string]string)
		}
		g.overlay[a][path] = text
	}
	return nil
}

func (g *graph) refresh(paths map[string]bool) error {
	batches := make(map[*adapter]map[string]bool)
	for path := range paths {
		p, local := g.layout.project(path)
		a := p.route(local)
		if g.indexes[a] != nil {
			if batches[a] == nil {
				batches[a] = make(map[string]bool)
			}
			batches[a][local] = true
		}
	}
	for a, batch := range batches {
		if err := g.indexes[a].refresh(batch); err != nil {
			return err
		}
	}
	return nil
}

func (g *graph) symbols(path string) ([]symbol, error) {
	p, local := g.layout.project(path)
	var a *adapter
	if p != nil {
		a = p.route(local)
	}
	if a == nil {
		return nil, fmt.Errorf("no adapter owns %q", path)
	}
	idx := g.indexes[a]
	if idx == nil {
		var err error
		if g.cache != nil {
			idx, err = g.cache.open(g, p, a)
		} else {
			idx, err = a.open(g.ctx, p.root, a, g.overlay[a])
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		g.indexes[a] = idx
	}
	return idx.symbols(local)
}

// A binding has to resolve to one exact declaration. Never guess based on a
// method suffix or create synthetic consumers for a stale contract.
func (g *graph) resolve(e endpoint) (*symbol, error) {
	doc, err := g.symbols(e.path)
	if err != nil {
		return nil, err
	}
	var found *symbol
	for _, s := range (target{name: e.name}).matches(doc, nil) {
		if s.Name == e.name {
			if found != nil {
				return nil, fmt.Errorf("ambiguous integration target %s#%s", e.path, e.name)
			}
			found = s
		}
	}
	return found, nil
}

// A reference without a declaration is terminal (for example an unused import).
func (g *graph) consumers(path string, s *symbol, warnings *[]string, visit func(occurrence)) error {
	p, local := g.layout.project(path)
	idx := g.indexes[p.route(local)]
	refs, err := idx.references(s)
	if err != nil {
		return err
	}
	for _, ref := range refs.locations {
		doc, err := idx.symbols(ref.path)
		if err != nil {
			return err
		}
		pos := ref.Range.Start
		at := impact.Step{Path: p.prefix + ref.path, Line: pos.Line + 1, Column: pos.Character + 1, Via: refs.via}
		visit(occurrence{at, owner(doc, pos), refs.kind})
	}
	for _, edge := range g.layout.links[endpoint{path, s.Name}] {
		to, err := g.resolve(edge.to)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if to == nil {
			warning := fmt.Sprintf("%s: unresolved %s#%s", edge.via, edge.to.path, edge.to.name)
			if !slices.Contains(*warnings, warning) {
				*warnings = append(*warnings, warning)
			}
			continue
		}
		pos := to.SelectionRange.Start
		at := impact.Step{Path: edge.to.path, Line: pos.Line + 1, Column: pos.Character + 1, Via: edge.via}
		visit(occurrence{at, to, edge.kind})
	}
	return nil
}
