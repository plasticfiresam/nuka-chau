package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

func put(t *testing.T, root, path, text string) {
	t.Helper()
	full := filepath.Join(root, path)
	if dir := filepath.Dir(full); dir != root {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(full, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func project(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	put(t, root, "tsconfig.json", `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","noEmit":true},"include":["*.ts","*.tsx"]}`)
	return root
}

func analyze(t *testing.T, root string, args ...string) []impact.File {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := Run(ctx, append([]string{"-root", root, "-json"}, args...), &out); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Files []impact.File `json:"files"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	return result.Files
}

func checkLevels(t *testing.T, files []impact.File, want map[string]int) {
	t.Helper()
	got := map[string]int{}
	for _, f := range files {
		if _, ok := got[f.Path]; ok {
			t.Fatalf("duplicate file %s", f.Path)
		}
		got[f.Path] = f.Level
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("levels: got %v, want %v; files: %+v", got, want, files)
	}
}

func TestImpact(t *testing.T) {
	root := project(t)
	put(t, root, "a.ts", `export class Price {
  total(n: number) {
    return n + 1;
  }
  other() { return 7; }
}`)
	put(t, root, "b.ts", `import { Price as Rate } from './a';
function local() { return new Rate().total(2); }
export const checkout = () => local();
export const unrelated = () => new Rate().other();`)
	put(t, root, "c.ts", `import { checkout as pay } from './b';
export function render() {
  const value = pay();
  return value;
}`)
	put(t, root, "other.ts", `import { unrelated } from './b'; export const x = unrelated();`)
	put(t, root, "shadow.ts", `class Price { total() { return 1; } } export const x = new Price().total();`)
	put(t, root, "d.ts", `import { render } from './c'; export const page = render();`)

	files := analyze(t, root, "-from", "a.ts:3", "-depth", "2")
	checkLevels(t, files, map[string]int{"a.ts": 0, "b.ts": 1, "c.ts": 2})
	want := []impact.Step{
		{Path: "a.ts", Line: 2, Column: 3, Symbol: "Price.total"},
		{Path: "b.ts", Line: 2, Column: 38, Symbol: "local"},
		{Path: "b.ts", Line: 3, Column: 31, Symbol: "checkout"},
		{Path: "c.ts", Line: 3, Column: 17, Symbol: "render"},
	}
	if !reflect.DeepEqual(files[2].Chain, want) {
		t.Fatalf("got chain %+v; want %+v", files[2].Chain, want)
	}
}

func TestCycleAndImports(t *testing.T) {
	root := project(t)
	put(t, root, "a.ts", "import { run } from './b';\nexport function start(n: number): number { return n ? run(n-1) : 0; }")
	put(t, root, "b.ts", "import { start } from './a';\nexport function run(n: number): number { return start(n); }")
	put(t, root, "c.ts", "import { run } from './b';\nexport const label = () => run(1);")
	put(t, root, "unused.ts", "import { start } from './a';\nexport const unrelated = 1;")
	put(t, root, "d.ts", "import { unrelated } from './unused';\nexport const value = unrelated;")
	checkLevels(t, analyze(t, root, "-from", "a.ts#start"),
		map[string]int{"a.ts": 0, "b.ts": 1, "c.ts": 2, "unused.ts": 1})
	checkLevels(t, analyze(t, root, "-from", "a.ts#start", "-from", "b.ts#run"),
		map[string]int{"a.ts": 0, "b.ts": 0, "c.ts": 1, "unused.ts": 1})
}

func TestGitImpact(t *testing.T) {
	root := project(t)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	put(t, root, "a file.ts", "export function price() {\n  return 1;\n}\nexport function keep() { return 2; }\n")
	put(t, root, "b.ts", "import { price } from './a file';\nexport function cart() { return price(); }\n")
	put(t, root, "c.ts", "import { cart } from './b';\nexport const show = () => cart();\n")
	put(t, root, "skip.ts", "import { keep } from './a file';\nexport const safe = keep();\n")
	git("update-index", "--add", "--", "a file.ts", "b.ts", "c.ts", "skip.ts", "tsconfig.json")
	base := git("write-tree")

	put(t, root, "a file.ts", "export function price() {\n  return 10;\n}\nexport function keep() { return 2; }\n")
	git("update-index", "--", "a file.ts")
	want := map[string]int{"a file.ts": 0, "b.ts": 1, "c.ts": 2}
	checkLevels(t, analyze(t, root, "-base", base), want)

	// The deleted declaration has no references in the current document.
	put(t, root, "a file.ts", "export function keep() { return 2; }\n")
	put(t, root, "new.ts", "export const newPrice = () => 4;\n")
	want["new.ts"] = 0
	files := analyze(t, root, "-base", base)
	checkLevels(t, files, want)
	for _, f := range files {
		if f.Level > 0 && f.Revision != base {
			t.Fatalf("deleted symbol should lead back to base: %+v", f)
		}
	}
}

func TestLiveTree(t *testing.T) {
	root, err := filepath.EvalSymlinks(project(t))
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "a.ts", "export function value() { return 1; }\n")
	orig := "import { value } from './a';\nexport const price = () => value();\nexport const other = () => 0;\n"
	put(t, root, "b.ts", orig)
	put(t, root, "c.ts", "import { price } from './b';\nexport const item = price();\n")
	put(t, root, "d.ts", "import { other } from './b';\nexport const item = other();\n")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	plan, err := loadLayout(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(ctx, plan, "HEAD")
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.close()
	}()
	w, err := s.watch()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ts := httptest.NewServer(s.handler(nil, 2))
	defer ts.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events?from=a.ts%23value&depth=2", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	scan := bufio.NewScanner(res.Body)
	check := func(target string, start time.Time) {
		t.Helper()
		for scan.Scan() {
			if scan.Text() == "" {
				continue
			}
			var r report
			if err := json.Unmarshal(bytes.TrimPrefix(scan.Bytes(), []byte("data: ")), &r); err != nil || r.Error != "" {
				t.Fatalf("stream: %s (%v)", scan.Text(), err)
			}
			checkLevels(t, r.Files, map[string]int{"a.ts": 0, "b.ts": 1, target: 2})
			t.Logf("%s: %v to receive tree", target, time.Since(start).Round(time.Millisecond))
			return
		}
		t.Fatalf("stream stopped before %s: %v", target, scan.Err())
	}
	check("c.ts", time.Now())
	start := time.Now()
	put(t, root, "save.tmp", strings.Replace(orig, "value();\nexport const other = () => 0", "0;\nexport const other = () => value()", 1))
	if err := os.Rename(filepath.Join(root, "save.tmp"), filepath.Join(root, "b.ts")); err != nil {
		t.Fatal(err)
	}
	check("d.ts", start)
	start = time.Now()
	put(t, root, "b.ts", orig)
	check("c.ts", start)
}
