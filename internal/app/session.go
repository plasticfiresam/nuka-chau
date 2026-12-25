package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
	"github.com/plasticfiresam/nuka-chau/internal/lsp"
)

type session struct {
	ctx      context.Context
	plan     *layout
	base     string
	fromPlan bool

	// All tabs reuse the same lazy indexes. LSP streams have a single writer.
	mu          sync.Mutex
	live, old   *graph
	oldKey      string
	parser      *lsp.Client
	comparisons map[string]cachedComparison
	updated     chan struct{}
	watchErr    error
	lastChanged time.Time
}

func newSession(ctx context.Context, plan *layout, base string) *session {
	return &session{ctx: ctx, plan: plan, base: base, live: newGraph(ctx, plan), updated: make(chan struct{})}
}

func (s *session) close() {
	s.live.close()
	if s.parser != nil {
		s.parser.Close()
		s.parser = nil
	}
	clear(s.comparisons)
	if s.old != nil {
		s.old.close()
		s.old = nil
	}
}

type report struct {
	impact.Network
	Snapshot string        `json:"snapshot,omitempty"`
	Delta    *planDelta    `json:"planDelta,omitempty"`
	Files    []impact.File `json:"files"`
	Changes  []change      `json:"changes,omitempty"`
	Warnings []string      `json:"warnings,omitempty"`
	Elapsed  int64         `json:"elapsedMs"`
	Latency  int64         `json:"latencyMs,omitempty"`
	Error    string        `json:"error,omitempty"`
}

func (s *session) analyze(from []string, depth int) (report, error) {
	start := time.Now()
	r := report{Network: impact.NewNetwork()}
	out := make(impact.Result)
	var current, previous []target
	if len(from) > 0 {
		for _, input := range from {
			t, err := s.plan.parseTarget(input)
			if err != nil {
				return report{}, err
			}
			current = append(current, t)
		}
	} else {
		var err error
		current, previous, err = s.changeTargets(out, &r)
		if err != nil {
			return report{}, err
		}
	}
	if err := s.live.walk(current, depth, len(from) > 0, "", out, &r); err != nil {
		return report{}, err
	}
	if len(previous) > 0 {
		if err := s.old.walk(previous, depth, false, s.base, out, &r); err != nil {
			return report{}, err
		}
	}
	r.Network.Score(out, depth)
	r.Files = out.Sorted()
	for _, f := range r.Files {
		if f.Level != 0 {
			break
		}
		if len(f.Sources) == 0 {
			r.AddFileRoot(f.Path)
		}
	}
	r.Elapsed = time.Since(start).Milliseconds()
	return r, nil
}

func qualify(dst []target, prefix string, src []target) []target {
	for _, t := range src {
		t.path = prefix + t.path
		dst = append(dst, t)
	}
	return dst
}

// A single traversal must never mix pre-change callers in one repository with
// post-change declarations in another. Cache the union of baseline overlays.
func (s *session) changeTargets(out impact.Result, r *report) ([]target, []target, error) {
	var current, previous []target
	var key strings.Builder
	diffs := make([]*changes, len(s.plan.projects))
	for i, p := range s.plan.projects {
		var c *changes
		var err error
		if s.fromPlan {
			c, err = s.live.cache.diff(p)
		} else {
			c, err = p.diff(s.ctx, s.base)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", p.root, err)
		}
		diffs[i] = c
		current = qualify(current, p.prefix, c.current)
		previous = qualify(previous, p.prefix, c.previous)
		key.WriteString(c.tree)
		key.WriteByte(0)
		for _, path := range c.paths {
			out.Source(p.prefix + path)
		}
	}
	if len(out) == 0 {
		clear(s.comparisons)
		return nil, nil, nil
	}
	if s.old == nil || s.oldKey != key.String() {
		if s.old != nil {
			s.old.close()
		}
		s.old, s.oldKey = newGraph(s.ctx, s.plan), key.String()
		s.old.cache = s.live.cache
	}
	files := make(map[string]comparison, len(out))
	for i, p := range s.plan.projects {
		diff := diffs[i]
		if err := s.old.pin(p, diff); err != nil {
			s.old.close()
			s.old = nil
			return nil, nil, err
		}
		for _, path := range diff.paths {
			c := s.compare(p, path, diff.blobs[path])
			files[c.Path] = c
			r.Changes = append(r.Changes, c.change)
		}
	}
	for path := range s.comparisons {
		if _, ok := files[path]; !ok {
			delete(s.comparisons, path)
		}
	}
	return semanticTargets(current, files, false), semanticTargets(previous, files, true), nil
}
