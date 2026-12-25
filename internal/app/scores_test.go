package app

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

func TestGraphGitSources(t *testing.T) {
	root := project(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := func(args ...string) string {
		t.Helper()
		out, err := git(ctx, root, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	const left = "export function left(){return 1}\n"
	const right = "export function right(){return 2}\n"
	put(t, root, "left.ts", left)
	put(t, root, "right.ts", right)
	put(t, root, "both.ts", "import {left} from './left';\nimport {right} from './right';\nexport const both=()=>left()+right();")
	cmd("init", "-q")
	cmd("update-index", "--add", "--", "left.ts", "right.ts", "both.ts", "tsconfig.json")
	cmd("update-ref", "refs/tags/before", cmd("write-tree"))
	plan, err := loadLayout(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(ctx, plan, "before")
	defer s.close()
	change := func(file, text string, points int) report {
		t.Helper()
		put(t, root, file, text)
		s.invalidate(map[string]bool{file: true}, false, time.Now(), nil)
		r, err := s.analyze(nil, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range r.Files {
			if f.Path == "both.ts" && f.Score == points {
				return r
			}
		}
		t.Fatalf("want %d points from independent file changes, got %+v", points, r.Files)
		return report{}
	}
	change("left.ts", strings.Replace(left, "1", "3", 1), 100)
	removed := change("right.ts", "", 200)
	var oldRight bool
	for _, n := range removed.Nodes {
		if n.File == "right.ts" && n.Symbol == "right" && n.Revision == "before" {
			oldRight = true
		}
	}
	if !oldRight {
		t.Fatal("missing deleted declaration in extended baseline")
	}
	change("left.ts", left, 100)
	cmd("update-index", "--", "right.ts")
	cmd("update-ref", "refs/tags/before", cmd("write-tree"))
	clean, err := s.analyze(nil, 2)
	if err != nil || len(clean.Nodes) != 0 || len(clean.Edges) != 0 {
		t.Fatalf("expected clean new base: %+v, %v", clean, err)
	}
	added := change("right.ts", right, 100)
	for _, n := range added.Nodes {
		if n.File == "right.ts" && n.Revision != "" {
			t.Fatalf("leaked old baseline: %+v", n)
		}
	}
}

func TestIndependentScores(t *testing.T) {
	for _, tc := range []struct {
		seeds []string
		want  []impact.Contribution
	}{
		{[]string{"price.ts#price"}, []impact.Contribution{{Path: "price.ts", Level: 2, Points: 50}}},
		{[]string{"tax.ts#tax", "rebate.ts#rebate"}, []impact.Contribution{{Path: "rebate.ts", Level: 1, Points: 100}, {Path: "tax.ts", Level: 1, Points: 100}}},
		{[]string{"tax.ts#tax", "price.ts#price", "price.ts#price"}, []impact.Contribution{{Path: "price.ts", Level: 2, Points: 50}, {Path: "tax.ts", Level: 1, Points: 100}}},
	} {
		args := []string{"-depth", "all"}
		for _, seed := range tc.seeds {
			args = append(args, "-from", seed)
		}
		r := readReport(t, "testdata/flow", args...)
		for _, f := range r.Files {
			switch f.Path {
			case "invoice.ts":
				if !reflect.DeepEqual(f.Contributors, tc.want) {
					t.Fatalf("%v: got %+v; want %+v", tc.seeds, f, tc.want)
				}
				total := 0
				for _, c := range tc.want {
					total += c.Points
				}
				if f.Score != total {
					t.Fatalf("invoice score: %+v", f)
				}
			case "price.ts":
				if f.Score != 0 || len(f.Contributors) != 0 {
					t.Fatalf("self credit: %+v", f)
				}
			case "tax.ts":
				if len(tc.seeds) == 3 && (f.Level != 0 || f.Score != 100 || f.Contributors[0].Path != "price.ts") {
					t.Fatalf("missing external impact on a source: %+v", f)
				}
			}
		}
	}
}

func TestScoresDoNotLeakAcrossSymbols(t *testing.T) {
	root := project(t)
	put(t, root, "left.ts", "export function a(){return 1}\nexport function b(){return 2}")
	put(t, root, "right.ts", "export function c(){return 3}")
	put(t, root, "common.ts", "import {a,b} from './left';\nimport {c} from './right';\nexport function first(){return a()+a()+b()}\nexport function second(){return c()}")
	put(t, root, "end.ts", "import {first} from './common';\nexport function end(){return first()}")
	r := readReport(t, root, "-from", "left.ts", "-from", "right.ts", "-depth", "all")
	checkLevels(t, r.Files, map[string]int{"left.ts": 0, "right.ts": 0, "common.ts": 1, "end.ts": 2})
	if r.Files[2].Score != 200 || r.Files[3].Score != 50 || r.Files[3].Contributors[0].Path != "left.ts" {
		t.Fatalf("unexpected scores: %+v", r.Files)
	}
}
