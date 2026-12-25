package app

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

const defaultLimit = 8

type contextQuery struct {
	limit  int
	focus  string
	expand bool
}

func (q contextQuery) validate() error {
	if q.limit < 1 || q.limit > 50 {
		return fmt.Errorf("limit must be between 1 and 50")
	}
	return nil
}

type finding struct {
	impact.Step
	Role         string                `json:"role"`
	Level        int                   `json:"level"`
	Revision     string                `json:"revision,omitempty"`
	Score        int                   `json:"score,omitempty"`
	Contributors []impact.Contribution `json:"contributors,omitempty"`
	From         *impact.Step          `json:"from,omitempty"`
	Chain        []impact.Step         `json:"chain,omitempty"`
	Code         string                `json:"code,omitempty"`
	evidence
}

type brief struct {
	Snapshot       string     `json:"snapshot,omitempty"`
	Delta          *planDelta `json:"planDelta,omitempty"`
	Version        int        `json:"version"`
	Mode           string     `json:"mode"`
	Base           string     `json:"base,omitempty"`
	Depth          any        `json:"depth"`
	Boundary       bool       `json:"boundary"`
	Verification   string     `json:"verification"`
	Changes        []change   `json:"changes,omitempty"`
	Sources        []finding  `json:"sources"`
	Local          []finding  `json:"local,omitempty"`
	Items          []finding  `json:"items"`
	Omitted        int        `json:"omitted"`
	OmittedSources int        `json:"omittedSources,omitempty"`
	OmittedChanges int        `json:"omittedChanges,omitempty"`
	OmittedLocal   int        `json:"omittedLocal,omitempty"`
	Warnings       []string   `json:"warnings,omitempty"`
	Elapsed        int64      `json:"elapsedMs"`
}

func role(path string) string {
	name := strings.ToLower(filepath.Base(path))
	switch {
	case strings.Contains(name, ".test."), strings.Contains(name, ".spec."), strings.HasSuffix(name, "test.php"), strings.HasSuffix(name, "_test.dart"), strings.HasSuffix(name, "_test.go"), strings.HasPrefix(name, "test_") && strings.HasSuffix(name, ".py"), strings.Contains(path, "/__tests__/"):
		return "test"
	case strings.Contains(name, ".stories."), strings.Contains(name, ".story."):
		return "story"
	}
	return "consumer"
}

// Rank files, not edges: importing the same symbol ten times must not exhaust
// a reading budget. A focus promotes an area, never cuts off its dependencies.
func (q contextQuery) rank(files []impact.File) []finding {
	type candidate struct {
		file     *impact.File
		role     string
		focus    bool
		terminal bool
	}
	focus := strings.ToLower(q.focus)
	var candidates []candidate
	for i := range files {
		f := &files[i]
		if f.Level == 0 {
			continue
		}
		last := f.Chain[len(f.Chain)-1]
		match := focus == "" || strings.Contains(strings.ToLower(f.Path), focus) || strings.Contains(strings.ToLower(last.Symbol), focus)
		candidates = append(candidates, candidate{f, role(f.Path), match, last.Symbol == ""})
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if a.focus != b.focus {
			if a.focus {
				return -1
			}
			return 1
		}
		if a.terminal != b.terminal {
			if a.terminal {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(b.file.Score, a.file.Score), cmp.Compare(a.file.Level, b.file.Level), cmp.Compare(len(a.file.Chain), len(b.file.Chain)), strings.Compare(a.file.Path, b.file.Path))
	})
	// Keep the strongest consumer first. Reserve the next available slot for
	// a reachable check, not an arbitrary helper in a tests directory.
	n := min(q.limit, len(candidates))
	if n > 1 && candidates[0].role == "consumer" {
		for i := 1; i < len(candidates); i++ {
			c := candidates[i]
			if c.terminal || c.role == "consumer" || !c.focus && candidates[1].focus {
				continue
			}
			copy(candidates[2:i+1], candidates[1:i])
			candidates[1] = c
			break
		}
	}
	items := make([]finding, 0, n)
	for _, c := range candidates[:n] {
		f := c.file
		last := len(f.Chain) - 1
		item := finding{Step: f.Chain[last], Role: c.role, Revision: f.Revision, Level: f.Level, Score: f.Score}
		if len(f.Contributors) > 1 {
			item.Contributors = f.Contributors
		}
		if q.expand {
			item.Chain = f.Chain
		} else {
			item.From = &f.Chain[last-1]
		}
		items = append(items, item)
	}
	return items
}

func (b *brief) origins(r *report, limit int) {
	byID := make(map[string]*impact.Node, len(r.Nodes))
	for i := range r.Nodes {
		n := &r.Nodes[i]
		byID[n.ID] = n
		b.Boundary = b.Boundary || n.Boundary
	}
	roots := make(map[string]bool, len(r.Roots))
	seen := make(map[endpoint]bool)
	credits := make(map[string]*impact.File)
	for i := range r.Files {
		f := &r.Files[i]
		if f.Level != 0 {
			b.Omitted++
			continue
		}
		credits[f.Path] = f
	}
	b.Omitted -= len(b.Items)
	for _, id := range r.Roots {
		n := byID[id]
		key := endpoint{n.File, n.Symbol}
		if n.Revision != "" && seen[key] {
			continue
		}
		seen[key] = true
		roots[id] = true
		if len(b.Sources) == limit {
			b.OmittedSources++
			continue
		}
		f := credits[n.File]
		b.Sources = append(b.Sources, finding{Step: impact.Step{Path: n.File, Line: n.Line, Column: n.Column, Symbol: n.Symbol}, Role: "source", Revision: n.Revision, Score: f.Score, Contributors: f.Contributors})
	}
	for _, edge := range r.Edges {
		if !roots[edge.From] {
			continue
		}
		from, to := byID[edge.From], byID[edge.To]
		if from.File != to.File || to.Symbol == "" || edge.From == edge.To {
			continue
		}
		if len(b.Local) == limit {
			b.OmittedLocal++
			continue
		}
		b.Local = append(b.Local, finding{Step: impact.Step{Path: to.File, Line: edge.Line, Column: edge.Column, Symbol: to.Symbol, Via: edge.Via}, Role: "local", Revision: to.Revision,
			From: &impact.Step{Path: from.File, Line: from.Line, Symbol: from.Symbol}})
	}
}

// The caller holds the session lock until evidence has been read from the
// corresponding working or baseline snapshot, not from a later LSP update.
func (s *session) context(from []string, depth int, q contextQuery) (brief, error) {
	start := time.Now()
	if err := q.validate(); err != nil {
		return brief{}, err
	}
	if s.watchErr != nil {
		return brief{}, s.watchErr
	}
	r, err := s.analyze(from, depth)
	if err != nil {
		return brief{}, err
	}
	return s.brief(r, from, depth, q, start), nil
}

func (s *session) brief(r report, from []string, depth int, q contextQuery, start time.Time) brief {
	b := brief{Version: 1, Mode: "plan", Snapshot: r.Snapshot, Delta: r.Delta, Depth: depth, Verification: "not_run", Sources: []finding{}, Items: q.rank(r.Files), Warnings: r.Warnings}
	if depth == allDepth {
		b.Depth = "all"
	}
	if len(from) == 0 {
		b.Mode, b.Base = "review", s.base
		b.Changes = r.Changes[:min(q.limit, len(r.Changes))]
		b.OmittedChanges = len(r.Changes) - len(b.Changes)
	}
	b.origins(&r, q.limit)
	s.enrich(&b)
	b.Elapsed = time.Since(start).Milliseconds()
	return b
}
