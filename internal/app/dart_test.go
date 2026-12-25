package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/plasticfiresam/nuka-chau/internal/lsp"
)

func dartProject(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("dart"); err != nil {
		t.Skip("Dart SDK not installed")
	}
	root := t.TempDir()
	put(t, root, "pubspec.yaml", "name: impact_demo\nenvironment:\n  sdk: '>=3.0.0 <4.0.0'\n")
	return root
}

func TestDartImpact(t *testing.T) {
	root := dartProject(t)
	put(t, root, "price.dart", `class Price {
  const Price();
  const Price.free();
  int build(int n) => n + 1;
  int other() => 3;
}`)
	put(t, root, "cart.dart", `import 'price.dart' as p;
int cart() => const p.Price().build(1);
int unrelated() => const p.Price.free().other();`)
	put(t, root, "screen.dart", "import 'cart.dart';\nint total() => cart();")
	put(t, root, "other.dart", "import 'cart.dart';\nint other() => unrelated();")
	files := analyze(t, root, "-from", "price.dart#Price.build")
	checkLevels(t, files, map[string]int{"price.dart": 0, "cart.dart": 1, "screen.dart": 2})
	if at := files[2].Chain[1]; at.Line != 2 || at.Symbol != "cart" {
		t.Fatalf("expected the actual method call, got %+v", at)
	}
	checkLevels(t, analyze(t, root, "-adapter", "dart", "-from", "price.dart#Price.free"),
		map[string]int{"price.dart": 0, "cart.dart": 1, "other.dart": 2})
}

func useFlutterSDK(t *testing.T, root string) {
	t.Helper()
	flutter, err := exec.LookPath("flutter")
	if err != nil {
		t.Skip("Flutter SDK not installed")
	}
	flutter, err = filepath.EvalSymlinks(flutter)
	if err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(filepath.Dir(filepath.Dir(flutter)), "packages", "flutter")
	if _, err := os.Stat(filepath.Join(pkg, "lib", "widgets.dart")); err != nil {
		t.Skip("flutter on PATH does not point to an SDK")
	}
	// Use the installed framework, without downloading packages or booting a device.
	cfg, err := json.Marshal(object{"configVersion": 2, "packages": []object{
		{"name": "flutter", "rootUri": lsp.FileURI(pkg), "packageUri": "lib/"},
		{"name": "impact_demo", "rootUri": "../", "packageUri": "lib/"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, ".dart_tool/package_config.json", string(cfg))
}

func TestFlutterWidgetImpact(t *testing.T) {
	root := dartProject(t)
	useFlutterSDK(t, root)
	put(t, root, "leaf.dart", `import 'package:flutter/widgets.dart';
class Leaf extends StatelessWidget {
  const Leaf({super.key});
  @override
  Widget build(BuildContext context) => const SizedBox();
}`)
	put(t, root, "panel.dart", `import 'package:flutter/widgets.dart';
import 'leaf.dart';
class Panel extends StatefulWidget {
  @override
  State<Panel> createState() => _PanelState();
}
class _PanelState extends State<Panel> {
  @override
  Widget build(BuildContext context) => const Leaf();
}`)
	put(t, root, "screen.dart", "import 'panel.dart';\nPanel showPanel() => Panel();")
	// Callers from separate libraries must be present in the first cold query,
	// before any file in the project has been opened by the user.
	put(t, root, "views/compact.dart", "import '../leaf.dart';\ncompact() => const Leaf();")
	put(t, root, "views/wide.dart", "import '../leaf.dart';\nwide() => const Leaf();")
	put(t, root, "other.dart", `import 'package:flutter/widgets.dart';
class Other extends StatelessWidget {
  @override
  Widget build(BuildContext context) => const SizedBox();
}`)
	files := analyze(t, root, "-adapter", "flutter", "-from", "leaf.dart:5", "-depth", "2")
	checkLevels(t, files, map[string]int{
		"leaf.dart": 0, "panel.dart": 1, "views/compact.dart": 1, "views/wide.dart": 1, "screen.dart": 2,
	})
	if got := files[1].Chain[1].Symbol; got != "_PanelState.build" {
		t.Fatalf("expected widget use in State.build, got %s", got)
	}
}

func TestDartGitRefresh(t *testing.T) {
	root, err := filepath.EvalSymlinks(dartProject(t))
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "a.dart", "int price() => 2;\nint tax() => 3;\n")
	put(t, root, "b.dart", "import 'a.dart';\nint total() => price();\n")
	put(t, root, "c.dart", "import 'a.dart';\nint vat() => tax();\n")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	gitCmd := func(args ...string) string {
		t.Helper()
		out, err := git(ctx, root, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	gitCmd("init", "-q")
	gitCmd("update-index", "--add", "--", "a.dart", "b.dart", "c.dart", "pubspec.yaml")
	base := strings.TrimSpace(gitCmd("write-tree"))
	plan, err := loadLayout(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(ctx, plan, base)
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
	_, updated := s.snapshot(nil, 2, false)
	for _, tc := range []struct{ source, consumer string }{
		{"int price() => 9;\nint tax() => 3;\n", "b.dart"},
		{"int price() => 2;\nint tax() => 5;\n", "c.dart"},
		{"int tax() => 3;\n", "b.dart"},
	} {
		put(t, root, "a.dart", tc.source)
		select {
		case <-updated:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		r, next := s.snapshot(nil, 2, true)
		if r.Error != "" {
			t.Fatal(r.Error)
		}
		checkLevels(t, r.Files, map[string]int{"a.dart": 0, tc.consumer: 1})
		t.Logf("%s: %d ms", tc.consumer, r.Latency)
		updated = next
	}
}
