package impact

import (
	"fmt"
	"io"
	"strconv"
)

// Node locates a declaration. IDs are opaque and local to one network.
type Node struct {
	ID       string `json:"id"`
	File     string `json:"file"`
	Symbol   string `json:"symbol,omitempty"`
	Kind     string `json:"kind"`
	Line     int    `json:"line,omitempty"`
	Column   int    `json:"column,omitempty"`
	Level    int    `json:"level"`
	Revision string `json:"revision,omitempty"`
	Boundary bool   `json:"boundary,omitempty"`
}

// Edge locates a specific use of a declaration in its consumer.
type Edge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Via    string `json:"via,omitempty"`
}

// Network describes impact propagation between declarations and uses.
type Network struct {
	Version int      `json:"version"`
	Roots   []string `json:"roots"`
	Nodes   []Node   `json:"nodes"`
	Edges   []Edge   `json:"edges"`
}

// NewNetwork returns a versioned network with empty, non-nil collections.
func NewNetwork() Network {
	return Network{Version: 1, Roots: []string{}, Nodes: []Node{}, Edges: []Edge{}}
}

// Add assigns a network-local ID to v and returns its node index.
func (n *Network) Add(v Node) int {
	i := len(n.Nodes)
	v.ID = "n" + strconv.Itoa(i)
	n.Nodes = append(n.Nodes, v)
	return i
}

// AddFileRoot appends a root for a change outside any declaration.
func (n *Network) AddFileRoot(path string) {
	i := n.Add(Node{File: path, Kind: "file"})
	n.Roots = append(n.Roots, n.Nodes[i].ID)
}

// Print writes the network's roots, nodes and edges in text form.
func (n *Network) Print(w io.Writer) {
	fmt.Fprint(w, "roots:")
	for _, id := range n.Roots {
		fmt.Fprint(w, " ", id)
	}
	fmt.Fprintln(w)
	for _, v := range n.Nodes {
		fmt.Fprintf(w, "%s  L%d  %s", v.ID, v.Level, v.File)
		if v.Line > 0 {
			fmt.Fprintf(w, ":%d:%d", v.Line, v.Column)
		}
		if v.Symbol != "" {
			fmt.Fprint(w, "#", v.Symbol)
		}
		if v.Revision != "" {
			fmt.Fprint(w, " [", v.Revision, "]")
		}
		if v.Boundary {
			fmt.Fprint(w, " [depth limit]")
		}
		fmt.Fprintln(w)
	}
	for _, e := range n.Edges {
		fmt.Fprintf(w, "%s → %s  %s  :%d:%d", e.From, e.To, e.Kind, e.Line, e.Column)
		if e.Via != "" {
			fmt.Fprint(w, " [", e.Via, "]")
		}
		fmt.Fprintln(w)
	}
}
