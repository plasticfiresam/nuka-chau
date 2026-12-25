package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func originalTree(t *testing.T, root string, paths ...string) string {
	t.Helper()
	cmd := func(args ...string) string {
		t.Helper()
		out, err := git(context.Background(), root, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	cmd("init", "-q")
	cmd(append([]string{"update-index", "--add", "--"}, paths...)...)
	return cmd("write-tree")
}

func hasEffect(c change, kind string) bool {
	return slices.ContainsFunc(c.Effects, func(e effect) bool { return e.Kind == kind })
}

func TestSemanticGit(t *testing.T) {
	root := project(t)
	const first = "export function round(n: number) { return Math.ceil(n); }\n"
	const second = "export function keep() { return 'a b'; }\n"
	put(t, root, "source.ts", first+second)
	put(t, root, "round.ts", "import {round} from './source'; export const value=round(2.5);")
	put(t, root, "keep.ts", "import {keep} from './source'; export const label=keep();")
	base := originalTree(t, root, "source.ts", "keep.ts", "round.ts", "tsconfig.json")
	plan, err := loadLayout(root, "ts", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s := newSession(ctx, plan, base)
	defer s.close()
	for _, tc := range []struct{ name, text, kind, effect, consumer string }{
		{"space", strings.Replace(first, "ceil(n)", "ceil( n )", 1) + second, "formatting", "", ""},
		{"call", strings.Replace(first, "ceil", "floor", 1) + second, "modified", "call", "round.ts"},
		{"signature", strings.Replace(first, "number", "number | null", 1) + second, "modified", "signature", "round.ts"},
		{"newline after return", strings.Replace(first, "return ", "return\n ", 1) + second, "modified", "return", "round.ts"},
		{"adjacent format and literal", strings.Replace(first, "return ", "return   ", 1) + strings.Replace(second, "a b", "ab", 1), "modified", "return", "keep.ts"},
		{"invalid syntax", strings.Replace(first, "ceil(n)", "ceil(n", 1) + second, "unknown", "", "round.ts"},
		{"format again", strings.Replace(first, "return ", "return  ", 1) + second, "formatting", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			put(t, root, "source.ts", tc.text)
			s.invalidate(map[string]bool{"source.ts": true}, false, time.Now(), nil)
			r, err := s.analyze(nil, 3)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Changes) != 1 || r.Changes[0].Kind != tc.kind || tc.effect != "" && !hasEffect(r.Changes[0], tc.effect) {
				t.Fatalf("unexpected delta: %+v", r.Changes)
			}
			if tc.name == "call" {
				var pair bool
				for _, e := range r.Changes[0].Effects {
					if e.Kind == "call" && e.Symbol == "round" && e.Before != nil && e.Before.Text == "Math.ceil(n)" && e.After != nil && e.After.Text == "Math.floor(n)" {
						pair = true
					}
				}
				if !pair {
					t.Fatalf("missing before/after: %+v", r.Changes)
				}
			}
			want := map[string]int{"source.ts": 0}
			if tc.consumer != "" {
				want[tc.consumer] = 1
			}
			checkLevels(t, r.Files, want)
		})
	}
	if err := os.Remove(filepath.Join(root, "source.ts")); err != nil {
		t.Fatal(err)
	}
	put(t, root, "new.ts", "export const extra = 1;")
	s.invalidate(map[string]bool{"source.ts": true, "new.ts": true}, false, time.Now(), nil)
	b, err := s.context(nil, 3, contextQuery{limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if b.Mode != "review" || len(b.Changes) != 2 || b.Changes[0].Kind != "added" || b.Changes[1].Kind != "deleted" || len(b.Items) != 2 {
		t.Fatalf("lost removal: %+v", b)
	}
	if !slices.ContainsFunc(b.Sources, func(f finding) bool { return f.Revision == base && strings.Contains(f.Code, "Math.ceil") }) {
		t.Fatalf("wrong source snapshot: %+v", b.Sources)
	}
}

func TestSemanticReboundImport(t *testing.T) {
	root := project(t)
	put(t, root, "old.ts", "export const load = () => 1;")
	put(t, root, "new.ts", "export const load = () => 2;")
	source := "import {load as read} from './old';\nexport const actual = () => read();\nexport const other = (read: () => number) => read();\n"
	put(t, root, "model.ts", source)
	put(t, root, "actual.ts", "import {actual} from './model'; export const value=actual();")
	put(t, root, "other.ts", "import {other} from './model'; export const value=other(()=>0);")
	base := originalTree(t, root, "old.ts", "new.ts", "model.ts", "actual.ts", "other.ts", "tsconfig.json")
	put(t, root, "model.ts", strings.Replace(source, "./old", "./new", 1))
	r := readReport(t, root, "-base", base)
	if len(r.Changes) != 1 || !hasEffect(r.Changes[0], "import") {
		t.Fatalf("unrecognized import change: %+v", r.Changes)
	}
	checkLevels(t, r.Files, map[string]int{"model.ts": 0, "actual.ts": 1})
}

func TestSemanticSyntax(t *testing.T) {
	s := newSession(context.Background(), &layout{}, "")
	defer s.close()
	for _, tc := range []struct{ path, before, after, kind, effect string }{
		{"a.ts", "const x = 1;", "const x=1;", "formatting", ""},
		{"a.ts", "const x = 1;", "const x = 2;", "modified", "value"},
		{"a.ts", "export function is(a) { return a && !Array.isArray(a) }", "export function is(a) { return a }", "modified", "condition"},
		{"a.ts", "// @ts-ignore\nconst x = a;", "// check\nconst x = a;", "modified", ""},
		{"a.tsx", "const x=<b> a b</b>", "const x=<b> ab</b>", "modified", ""},
		{"a.tsx", "const x=<b> a</b>", "const x=<b>a</b>", "modified", ""},
		{"a.js", "const x = /a b/", "const x = /ab/", "modified", ""},
		{"a.php", "<?php function x() { return 1; }", "<?php function x(){ return  1; }", "formatting", ""},
		{"a.php", "<?php function x() { return __LINE__; }", "<?php function x() {\nreturn __LINE__; }", "modified", ""},
		{"a.php", "<?php class A {function x($b) { if ($b) return 1; }}", "<?php class A {function x($b) { if (!$b) return 1; }}", "modified", "condition"},
		{"a.vue", "<script setup lang=\"ts\">const x = 2</script>", "<script setup lang=\"ts\">const x=2</script>", "formatting", ""},
		{"a.vue", "<template><b>hello</b></template>", "<template><b>bye</b></template>", "modified", "template"},
		{"a.vue", "<template><div/></template><style>b{color:red}</style>", "<template><div/></template><style>b{color:blue}</style>", "modified", "style"},
		{"a.vue", "<template><b/></template>", "<template><b></template>", "unknown", ""},
	} {
		var c comparison
		if err := s.inspect("compare", object{"path": tc.path, "before": tc.before, "after": tc.after}, &c); err != nil {
			t.Fatal(err)
		}
		if c.Kind != tc.kind || tc.effect != "" && !hasEffect(c.change, tc.effect) {
			t.Errorf("%s: %s → %s: %+v", tc.path, tc.before, tc.after, c)
		}
	}
}
