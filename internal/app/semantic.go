package app

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"github.com/plasticfiresam/nuka-chau/internal/lsp"
)

type fragment struct {
	Line int    `json:"line"`
	Text string `json:"text,omitempty"`
}

type effect struct {
	Kind   string    `json:"kind"`
	Symbol string    `json:"symbol,omitempty"`
	Before *fragment `json:"before,omitempty"`
	After  *fragment `json:"after,omitempty"`
}

type change struct {
	Path      string   `json:"path"`
	Kind      string   `json:"kind"`
	Effects   []effect `json:"effects,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

type lineRange struct{ First, Last int }

type comparison struct {
	change
	OldSkip, NewSkip []lineRange
	OldUses, NewUses []int
}

type cachedComparison struct {
	blob   string
	digest [sha256.Size]byte
	result comparison
}

func hasParser(path string) bool {
	switch filepath.Ext(path) {
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".php", ".vue":
		return true
	}
	return false
}

// One local worker per session, lazy even in a multi-language workspace.
// This process runs only bundled parsers, never imports the target project.
func (s *session) inspect(method string, params object, dst any) error {
	if s.parser == nil {
		dir := filepath.Dir(astServer())
		if _, err := os.Stat(filepath.Join(dir, "node_modules", "vscode-languageserver")); err != nil {
			return fmt.Errorf("AST dependencies unavailable; run npm ci --prefix adapters --ignore-scripts in Nuka Chau")
		}
		var err error
		s.parser, err = lsp.Start(s.ctx, dir, lsp.Config{Name: "AST", Command: "node", Args: []string{filepath.Join(dir, "semantic.cjs"), "--stdio"}})
		if err != nil {
			return err
		}
	}
	return s.parser.Call("nuka/"+method, params, dst)
}

func (s *session) compare(p *projectRoot, local, blob string) comparison {
	path := p.prefix + local
	c := comparison{change: change{Path: path, Kind: "unknown"}}
	if blob == "" {
		c.Kind = "added"
		return c
	}
	data, err := readSource(p.root, local)
	if os.IsNotExist(err) {
		c.Kind = "deleted"
		return c
	}
	if err != nil {
		c.Reason = err.Error()
		return c
	}
	if !hasParser(path) {
		c.Reason = "no structural comparison for " + filepath.Ext(path)
		return c
	}
	before := s.old.overlay[p.route(local)][local]
	if !utf8.Valid(data) || !utf8.ValidString(before) {
		c.Reason = "source is not UTF-8"
		return c
	}
	digest := sha256.Sum256(data)
	if cached, ok := s.comparisons[path]; ok && cached.blob == blob && cached.digest == digest {
		return cached.result
	}
	if err := s.inspect("compare", object{"path": path, "before": before, "after": string(data)}, &c); err != nil {
		c.Reason = err.Error()
		return c
	}
	if s.comparisons == nil {
		s.comparisons = make(map[string]cachedComparison)
	}
	s.comparisons[path] = cachedComparison{blob, digest, c}
	return c
}

// Git may put a reformatted declaration and an edited neighbour in one hunk.
// Subtract only complete declarations matched by the parser in both snapshots.
func semanticTargets(targets []target, files map[string]comparison, old bool) []target {
	var kept []target
	for _, t := range targets {
		c := files[t.path]
		if c.Kind == "formatting" {
			continue
		}
		ranges := c.NewSkip
		if old {
			ranges = c.OldSkip
		}
		for _, span := range ranges {
			if span.First > t.last {
				break
			}
			if span.Last < t.first {
				continue
			}
			if t.first < span.First {
				part := t
				part.last = span.First - 1
				kept = append(kept, part)
			}
			t.first = span.Last + 1
		}
		if t.first <= t.last {
			kept = append(kept, t)
		}
	}
	// A changed static import has no outline of its own. Seed declarations
	// using that local binding, even when their own text did not change.
	for _, path := range slices.Sorted(maps.Keys(files)) {
		c := files[path]
		uses := c.NewUses
		if old {
			uses = c.OldUses
		}
		for _, line := range uses {
			kept = append(kept, target{path: path, first: line, last: line})
		}
	}
	return kept
}
