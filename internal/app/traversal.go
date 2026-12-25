package app

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

// A zero line selects the whole file, unless a qualified name was supplied.
// Git ranges and explicit locations are one-based and inclusive.
type target struct {
	path, name  string
	first, last int
}

func (l *layout) parseTarget(input string) (target, error) {
	var t target
	path, name, named := strings.Cut(input, "#")
	if named {
		if name == "" {
			return t, fmt.Errorf("missing symbol in %q", input)
		}
		t.name = name
	} else if i := strings.LastIndexByte(path, ':'); i >= 0 {
		line, err := strconv.Atoi(path[i+1:])
		if err != nil || line < 1 {
			return t, fmt.Errorf("expected file:line, got %q", input)
		}
		t.first, t.last, path = line, line, path[:i]
	}
	t.path = filepath.ToSlash(filepath.Clean(path))
	if !l.accepts(t.path) {
		return t, fmt.Errorf("no adapter owns %q; use a relative source path from %s", path, l.name)
	}
	return t, nil
}

func (t target) matches(symbols []symbol, dst []*symbol) []*symbol {
	for i := range symbols {
		s := &symbols[i]
		if t.first != 0 && (s.Range.Start.Line >= t.last || s.Range.End.compare(position{Line: t.first - 1}) <= 0) {
			continue
		}
		before := len(dst)
		dst = t.matches(s.Children, dst)
		if t.name != "" {
			if t.name == s.Name || strings.HasSuffix(s.Name, "."+t.name) {
				dst = append(dst, s)
			}
		} else if t.first == 0 || len(dst) == before || (t.first != t.last && s.SelectionRange.Start.Line+1 >= t.first && s.SelectionRange.Start.Line+1 <= t.last) {
			// Editing one member must not mark every user of the class.
			dst = append(dst, s)
		}
	}
	return dst
}

type trace struct {
	at     impact.Step
	owner  *symbol
	parent *trace
	hops   int
}

// Keep one shortest explanation per file, preferring a concrete use over a
// bare import. Only materialize its path if it improves the current answer.
func (t *trace) record(r impact.Result, level int, revision string) {
	prev := r[t.at.Path]
	if prev != nil {
		if prev.Level < level || prev.Level == 0 {
			return
		}
		if prev.Level == level {
			oldUse := prev.Chain[len(prev.Chain)-1].Symbol != ""
			newUse := t.owner != nil
			if (oldUse && !newUse) || (oldUse == newUse && len(prev.Chain) <= t.hops+1) {
				return
			}
		}
	}
	chain := make([]impact.Step, t.hops+1)
	for p := t; p != nil; p = p.parent {
		chain[p.hops] = p.at
	}
	r[t.at.Path] = &impact.File{Path: t.at.Path, Level: level, Chain: chain, Revision: revision}
}

func (g *graph) walk(targets []target, depth int, manual bool, revision string, out impact.Result, r *report) error {
	if len(targets) == 0 {
		return nil
	}
	var queue []*trace
	walk := traversal{Network: &r.Network, revision: revision, depth: depth, ids: make(map[*symbol]int), terminals: make(map[site]int)}
	for _, t := range targets {
		doc, err := g.symbols(t.path)
		if err != nil {
			return err
		}
		matches := t.matches(doc, nil)
		if manual && (t.name != "" || t.first != 0) && len(matches) != 1 {
			if len(matches) == 0 {
				return fmt.Errorf("%s: no declaration at the requested location", t.path)
			}
			return fmt.Errorf("%s: ambiguous selection; use file#Class.method or a unique line", t.path)
		}
		file := out.Source(t.path)
		for _, s := range matches {
			id, fresh := walk.declaration(t.path, s, 0)
			if !fresh {
				continue
			}
			r.Roots = append(r.Roots, r.Nodes[id].ID)
			at := impact.Step{Path: t.path, Line: s.SelectionRange.Start.Line + 1, Column: s.SelectionRange.Start.Character + 1, Symbol: s.Name}
			if !slices.ContainsFunc(file.Sources, func(p impact.Step) bool { return p.Symbol == s.Name }) {
				file.Sources = append(file.Sources, at)
			}
			queue = append(queue, &trace{at: at, owner: s})
		}
	}
	// Local calls join this frontier. Crossing a file joins the next one.
	// An improved local distance invalidates the older pending entry.
	for level := 0; len(queue) != 0 && (depth == allDepth || level < depth); level++ {
		var next []*trace
		for len(queue) > 0 {
			from := queue[0]
			queue = queue[1:]
			id := walk.ids[from.owner]
			if r.Nodes[id].Level != level {
				continue
			}
			err := g.consumers(from.at.Path, from.owner, &r.Warnings, func(use occurrence) {
				distance := level
				if use.at.Path != from.at.Path {
					distance++
				}
				expand := walk.connect(id, use, distance)
				if !expand && distance == level {
					return
				}
				to := &trace{use.at, use.owner, from, from.hops + 1}
				if use.owner != nil {
					to.at.Symbol = use.owner.Name
				}
				if distance == level {
					queue = append(queue, to)
				} else {
					to.record(out, distance, revision)
					if expand && distance != depth {
						next = append(next, to)
					}
				}
			})
			if err != nil {
				return err
			}
		}
		queue = next
	}
	return nil
}
