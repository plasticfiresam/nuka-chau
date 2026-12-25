package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

func readReport(t *testing.T, root string, args ...string) report {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := Run(ctx, append([]string{"-root", root, "-json"}, args...), &out); err != nil {
		t.Fatal(err)
	}
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Version != 1 || r.Nodes == nil || r.Roots == nil || r.Edges == nil {
		t.Fatalf("missing graph contract: %s", out.String())
	}
	return r
}

func TestGraphTopology(t *testing.T) {
	r := readReport(t, "testdata/flow", "-from", "price.ts#price", "-depth", "all")
	checkLevels(t, r.Files, map[string]int{"price.ts": 0, "tax.ts": 1, "rebate.ts": 1, "invoice.ts": 2})
	byID := map[string]impact.Node{}
	byName := map[string]string{}
	for _, n := range r.Nodes {
		if n.ID == "" || byID[n.ID].ID != "" {
			t.Fatalf("invalid node ID %+v", n)
		}
		byID[n.ID] = n
		if n.Symbol != "" {
			if byName[n.Symbol] != "" {
				t.Fatalf("duplicate %s", n.Symbol)
			}
			byName[n.Symbol] = n.ID
		}
	}
	if len(r.Roots) != 1 || byID[r.Roots[0]].Symbol != "price" {
		t.Fatalf("wrong roots: %+v", r)
	}
	want := map[string]int{"price→rebate": 1, "price→tax": 1, "rebate→invoice": 1, "tax→invoice": 1, "invoice→preview": 2, "preview→invoice": 1}
	seen := map[impact.Edge]bool{}
	for _, e := range r.Edges {
		a, b := byID[e.From], byID[e.To]
		if a.ID == "" || b.ID == "" || seen[e] || e.Line < 1 || e.Column < 1 {
			t.Fatalf("dangling, duplicated or unlocated edge: %+v", e)
		}
		seen[e] = true
		if b.Symbol != "" {
			want[a.Symbol+"→"+b.Symbol]--
		}
	}
	for k, n := range want {
		if n != 0 {
			t.Errorf("%s: difference %d; edges: %+v", k, n, r.Edges)
		}
	}
	if byID[byName["preview"]].Level != 2 {
		t.Fatal("local edge increased impact level")
	}
}

func TestGraphDepth(t *testing.T) {
	root := project(t)
	put(t, root, "p0.ts", "export function step0(){return 0}")
	for i := 1; i <= 22; i++ {
		put(t, root, fmt.Sprintf("p%d.ts", i), fmt.Sprintf("import {step%[1]d} from './p%[1]d';\nexport function step%[2]d(){return step%[1]d()}", i-1, i))
	}
	for _, depth := range []string{"0", "1", "21", "all"} {
		r := readReport(t, root, "-depth", depth, "-from", "p0.ts#step0")
		n := map[string]int{"0": 0, "1": 1, "21": 21, "all": 22}[depth]
		last := r.Files[len(r.Files)-1]
		if last.Level != n || last.Path != fmt.Sprintf("p%d.ts", n) || len(r.Files) != n+1 {
			t.Errorf("depth %s: %v", depth, last)
		}
		for _, node := range r.Nodes {
			if node.Level > n {
				t.Errorf("depth %s escaped: %+v", depth, node)
			}
		}
		if depth == "0" && len(r.Edges) != 0 {
			t.Fatal("depth zero must show only sources")
		}
	}
	for _, invalid := range []string{"-1", "no"} {
		var b bytes.Buffer
		if err := Run(context.Background(), []string{"-root", root, "-from", "p0.ts", "-depth", invalid}, &b); err == nil || !strings.Contains(err.Error(), "depth") {
			t.Errorf("expected depth error, got %v", err)
		}
	}
}

func TestGraphShorterLocalPath(t *testing.T) {
	root := project(t)
	put(t, root, "a.ts", "import {b} from './b';\nexport function root(){return 1}\nexport function local(){return root()}\nexport function joined(){return b()+local()}")
	put(t, root, "b.ts", "export function b(){return 2}")
	put(t, root, "c.ts", "import {joined} from './a';\nexport const result = joined();")
	r := readReport(t, root, "-from", "b.ts#b", "-from", "a.ts#root", "-depth", "1")
	checkLevels(t, r.Files, map[string]int{"a.ts": 0, "b.ts": 0, "c.ts": 1})
	var join string
	for _, n := range r.Nodes {
		if n.Symbol == "joined" && n.Level == 0 {
			join = n.ID
		}
	}
	incoming := 0
	for _, e := range r.Edges {
		if e.To == join {
			incoming++
		}
	}
	if len(r.Roots) != 2 || incoming != 2 {
		t.Fatalf("lost an alternative or used stale distance: %+v", r)
	}
}
