package app

import "github.com/plasticfiresam/nuka-chau/internal/impact"

type occurrence struct {
	at    impact.Step
	owner *symbol
	kind  string
}

type site struct {
	file         string
	line, column int
}

// Resolve identities separately for HEAD and working files. The same source
// position in the two snapshots may describe completely different symbols.
type traversal struct {
	*impact.Network
	revision  string
	depth     int
	ids       map[*symbol]int
	terminals map[site]int
}

func (t *traversal) declaration(path string, s *symbol, level int) (int, bool) {
	if i, ok := t.ids[s]; ok {
		if t.Nodes[i].Level <= level {
			return i, false
		}
		// A zero-cost local path beat a pending file transition.
		t.Nodes[i].Level, t.Nodes[i].Boundary = level, false
		return i, true
	}
	pos := s.SelectionRange.Start
	i := t.Add(impact.Node{File: path, Symbol: s.Name, Kind: "declaration", Line: pos.Line + 1, Column: pos.Character + 1, Level: level, Revision: t.revision, Boundary: level == t.depth})
	t.ids[s] = i
	return i, true
}

// Record every distinct site, including edges to already expanded nodes.
// Only the shortest-distance frontier decides whether to expand the target.
func (t *traversal) connect(from int, use occurrence, level int) bool {
	at := use.at
	var to int
	var improved bool
	if use.owner != nil {
		to, improved = t.declaration(at.Path, use.owner, level)
	} else {
		key := site{at.Path, at.Line, at.Column}
		if i, ok := t.terminals[key]; ok {
			to = i
			t.Nodes[i].Level = min(t.Nodes[i].Level, level)
		} else {
			to = t.Add(impact.Node{File: at.Path, Kind: "reference", Line: at.Line, Column: at.Column, Level: level, Revision: t.revision})
			t.terminals[key] = to
		}
	}
	e := impact.Edge{From: t.Nodes[from].ID, To: t.Nodes[to].ID, Kind: use.kind, Line: at.Line, Column: at.Column, Via: at.Via}
	// Native references are ordered by file and position, and configured
	// bindings are deduplicated when the workspace is loaded.
	if len(t.Edges) == 0 || t.Edges[len(t.Edges)-1] != e {
		t.Edges = append(t.Edges, e)
	}
	return improved
}
