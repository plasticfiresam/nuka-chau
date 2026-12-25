package impact

import (
	"maps"
	"slices"
)

// Contribution records a changed file's influence on another file.
type Contribution struct {
	Path   string `json:"path"`
	Level  int    `json:"level"`
	Points int    `json:"points"`
}

func (f *File) credit(source string, distance int) {
	if f.Path == source {
		return
	}
	// Each source's frontier arrives in order of increasing file distance.
	if n := len(f.Contributors); n > 0 && f.Contributors[n-1].Path == source {
		return
	}
	points := max(1, 100/distance)
	f.Contributors = append(f.Contributors, Contribution{source, distance, points})
	f.Score += points
}

// Score adds each changed file's influence to files, bounded by file depth.
// Files must contain a summary for every node's file; a negative depth is unlimited.
func (n *Network) Score(files Result, depth int) {
	// Keep the propagation graph at symbol granularity. Collapsing it to files
	// first would spread a change through unrelated methods in the same file.
	if len(n.Edges) == 0 {
		return
	}
	if len(n.Roots) == 1 {
		// Git can also mark files changed outside any declaration. They can
		// receive external influence despite their zero summary level.
		onlySource := true
		for _, f := range files {
			if f.Level == 0 && f.Path != n.Nodes[0].File {
				onlySource = false
				break
			}
		}
		if onlySource {
			for _, f := range files {
				if f.Level > 0 {
					f.credit(n.Nodes[0].File, f.Level)
				}
			}
			return
		}
	}
	ids := make(map[string]int, len(n.Nodes))
	for i := range n.Nodes {
		ids[n.Nodes[i].ID] = i
	}
	roots := make(map[string][]int)
	for _, id := range n.Roots {
		i := ids[id]
		path := n.Nodes[i].File
		roots[path] = append(roots[path], i)
	}
	adj := make([][]int, len(n.Nodes))
	for _, e := range n.Edges {
		i := ids[e.From]
		adj[i] = append(adj[i], ids[e.To])
	}
	// One traversal per changed file, not per symbol, revision or path.
	// Distinct node IDs keep old and working copies disconnected.
	seen := make([]int, len(n.Nodes))
	var queue, next []int
	for round, source := range slices.Sorted(maps.Keys(roots)) {
		queue = append(queue[:0], roots[source]...)
		for level := 0; len(queue) > 0; level++ {
			for i := 0; i < len(queue); i++ {
				v := queue[i]
				if seen[v] == round+1 {
					continue
				}
				seen[v] = round + 1
				path := n.Nodes[v].File
				files[path].credit(source, level)
				for _, to := range adj[v] {
					if seen[to] == round+1 {
						continue
					}
					if n.Nodes[to].File == path {
						queue = append(queue, to)
					} else if level != depth {
						next = append(next, to)
					}
				}
			}
			queue, next = next, queue[:0]
		}
	}
}
