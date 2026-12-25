package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func workspaceReport(t *testing.T, manifest string, args ...string) report {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := Run(ctx, append([]string{"-workspace", manifest, "-json"}, args...), &out); err != nil {
		t.Fatal(err)
	}
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestWorkspaceContract(t *testing.T) {
	if _, err := exec.LookPath("dart"); err != nil {
		t.Skip("Dart SDK not installed")
	}
	manifest := "testdata/shop/workspace.json"
	r := workspaceReport(t, manifest, "-from", "api/quote.ts#quote")
	checkLevels(t, r.Files, map[string]int{"api/quote.ts": 0, "api/openapi.yaml": 1, "app/lib/quote.dart": 2, "app/lib/price_label.dart": 3})
	chain := r.Files[3].Chain
	if chain[1].Symbol != "getQuote" || chain[1].Line != 6 || chain[2].Symbol != "Quote.fromJson" || chain[2].Via != "OpenAPI · getQuote" || chain[3].Symbol != "priceLabel" || chain[3].Line != 4 {
		t.Fatalf("wrong contract evidence: %+v", chain)
	}
	r = workspaceReport(t, manifest, "-from", "api/openapi.yaml#schemas.Quote", "-depth", "1")
	checkLevels(t, r.Files, map[string]int{"api/openapi.yaml": 0, "app/lib/quote.dart": 1})
	if hop := r.Files[1].Chain[1]; hop.Via != "OpenAPI $ref" || hop.Line != 13 || hop.Symbol != "getQuote" {
		t.Fatalf("expected the operation referencing the schema, got %+v", hop)
	}
	r = workspaceReport(t, manifest, "-from", "api/openapi.yaml:16")
	checkLevels(t, r.Files, map[string]int{"api/openapi.yaml": 0})
}

func TestWorkspaceToFlutter(t *testing.T) {
	if _, err := exec.LookPath("dart"); err != nil {
		t.Skip("Dart SDK not installed")
	}
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata/shop")); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(root, "app")
	useFlutterSDK(t, app)
	put(t, app, "lib/badge.dart", `import 'package:flutter/widgets.dart';
import 'price_label.dart';
class Badge extends StatelessWidget {
  const Badge(this.data);
  final Map<String, Object?> data;
  @override
  Widget build(BuildContext context) => Text(priceLabel(data));
}`)
	put(t, app, "lib/cart.dart", "import 'badge.dart';\nBadge cart(Map<String, Object?> data) => Badge(data);")
	r := workspaceReport(t, filepath.Join(root, "workspace.json"), "-from", "api/quote.ts#quote", "-depth", "5")
	checkLevels(t, r.Files, map[string]int{"api/quote.ts": 0, "api/openapi.yaml": 1, "app/lib/quote.dart": 2, "app/lib/price_label.dart": 3, "app/lib/badge.dart": 4, "app/lib/cart.dart": 5})
	if last := r.Files[5].Chain[5]; last.Via != "flutter" || last.Symbol != "cart" {
		t.Fatalf("expected an implicit widget edge: %+v", last)
	}
}

func TestWorkspaceMixedRootCycle(t *testing.T) {
	root := dartProject(t)
	put(t, root, "payload.ts", "export function send() { return 42; }")
	put(t, root, "payload.dart", "int send() => 5;\nint receive() => 12;")
	put(t, root, "other.dart", "import 'payload.dart';\nint unrelated() => send();")
	put(t, root, "view.dart", "import 'payload.dart';\nint render() => receive();")
	put(t, root, "config.json", `{
  "projects":[{"id":"all","root":".","adapters":["ts","dart"],"frameworks":[]}],
  "integrations":[
    {"type":"link","from":"all/payload.ts#send","to":"all/payload.dart#receive","label":"events"},
    {"type":"link","from":"all/payload.dart#receive","to":"all/payload.ts#send"}
  ]
}`)
	r := workspaceReport(t, filepath.Join(root, "config.json"), "-from", "all/payload.ts#send")
	checkLevels(t, r.Files, map[string]int{"all/payload.ts": 0, "all/payload.dart": 1, "all/view.dart": 2})
	if r.Files[2].Chain[1].Via != "events" {
		t.Fatalf("missing link label: %+v", r.Files[2])
	}
}

func TestWorkspaceGitWatch(t *testing.T) {
	api, client := project(t), project(t)
	put(t, api, "index.ts", "export const serve = () => 1;\n")
	const contract = `{"openapi":"3.0.3","paths":{"/q":{"get":{"operationId":"quote"}}}}`
	put(t, api, "spec.json", contract)
	put(t, client, "index.ts", "export function consume() { return 2; }\n")
	put(t, client, "page.ts", "import {consume} from './index';\nexport const view = consume();\n")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, dir := range []string{api, client} {
		cmd := func(args ...string) string {
			t.Helper()
			data, err := git(ctx, dir, nil, args...)
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSpace(string(data))
		}
		cmd("init", "-q")
		cmd("update-index", "--add", "--", "index.ts", "tsconfig.json")
		if dir == api {
			cmd("update-index", "--add", "--", "spec.json")
		} else {
			cmd("update-index", "--add", "--", "page.ts")
		}
		cmd("update-ref", "refs/tags/before", cmd("write-tree"))
	}
	manifest := t.TempDir()
	config, err := json.Marshal(object{
		"projects":     []object{{"id": "api", "root": api}, {"id": "ui", "root": client}},
		"integrations": []object{{"type": "openapi", "from": "api/index.ts#serve", "spec": "api/spec.json", "operationId": "quote", "to": "ui/index.ts#consume"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	put(t, manifest, "config.json", string(config))
	plan, err := loadLayout(".", "", filepath.Join(manifest, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(ctx, plan, "before")
	defer func() { s.mu.Lock(); defer s.mu.Unlock(); s.close() }()
	watcher, err := s.watch()
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	manual := []string{"api/index.ts#serve"}
	r, next := s.snapshot(manual, 3, false)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	want := map[string]int{"api/index.ts": 0, "api/spec.json": 1, "ui/index.ts": 2, "ui/page.ts": 3}
	checkLevels(t, r.Files, want)
	change := func(dir, file, data string, from []string) report {
		t.Helper()
		put(t, dir, file, data)
		select {
		case <-next:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		r, next = s.snapshot(from, 3, true)
		if r.Error != "" {
			t.Fatal(r.Error)
		}
		return r
	}
	changed := change(api, "spec.json", strings.Replace(contract, "quote", "renamed", 1), manual)
	checkLevels(t, changed.Files, map[string]int{"api/index.ts": 0})
	if len(changed.Warnings) != 1 || !strings.Contains(changed.Warnings[0], "api/spec.json#quote") {
		t.Fatalf("expected a stale binding warning, got %+v", changed)
	}
	checkLevels(t, change(api, "spec.json", contract, manual).Files, want)
	checkLevels(t, change(client, "page.ts", "export const view = 1;\n", manual).Files,
		map[string]int{"api/index.ts": 0, "api/spec.json": 1, "ui/index.ts": 2})
	checkLevels(t, change(client, "page.ts", "import {consume} from './index';\nexport const view = consume();\n", nil).Files, map[string]int{})
	deleted := change(api, "index.ts", "", nil)
	checkLevels(t, deleted.Files, want)
	if deleted.Files[3].Revision != "before" {
		t.Fatalf("missing baseline evidence: %+v", deleted)
	}
}

func TestWorkspaceRejectsAmbiguousOwnership(t *testing.T) {
	root := t.TempDir()
	for _, projects := range []string{
		`[{"id":"x","root":".","adapters":["ts","typescript"]}]`,
		`[{"id":"x","root":".","frameworks":["flutter"]}]`,
		`[{"id":"x","root":"."},{"id":"y","root":"."}]`,
	} {
		put(t, root, "workspace.json", `{"projects":`+projects+`}`)
		if _, err := loadLayout(".", "", filepath.Join(root, "workspace.json")); err == nil {
			t.Errorf("accepted ambiguous or incompatible projects: %s", projects)
		}
	}
}
