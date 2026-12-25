package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func phpProject(t *testing.T, body string) string {
	t.Helper()
	root := project(t)
	// Consumers sort before declarations, so resolution cannot depend on open order.
	put(t, root, "app/Components/Widget.php", `<?php namespace App\Components;
use App\Values\Label as Text;
use App\Values\Factory;
class Widget { public function text() { `+body+` } }`)
	put(t, root, "app/Components/Banner.php", `<?php namespace App\Components;
class Banner extends Widget { public function render() { return $this->text(); } }`)
	put(t, root, "app/Values/Label.php", `<?php namespace App\Values;
class Label {
 public static function from($value): self { return new self(); }
 public function again(): ?self { return $this; }
 public function resolve($locale) { return $locale; }
}`)
	put(t, root, "app/Values/Other.php", `<?php namespace App\Values;
class Other { public function resolve($locale) { return $locale; } public function text() {} }
class Unrelated { public function render(Other $value) { return $value->resolve('en'); } }`)
	put(t, root, "routes/web.php", `<?php use App\Components\Banner as Page;
Route::get('/page', [Page::class, 'render']);`)
	return root
}

func TestPHPFactoryAndInheritedReceiver(t *testing.T) {
	for _, body := range []string{
		`return Text::from('hello')->resolve('en');`,
		`$value = Text::from('hello'); return $value?->again()?->resolve('en');`,
		`$value = new Text(); return $value->again()->resolve('en');`,
		`return Factory::make()?->resolve('en');`,
	} {
		t.Run(body, func(t *testing.T) {
			root := phpProject(t, body)
			put(t, root, "app/Values/Factory.php", `<?php namespace App\Values;
use App\Values\Label as Value;
class Factory { public static function make(): ?Value { return null; } }`)
			r := readReport(t, root, "-adapter", "php", "-from", "app/Values/Label.php#Label.resolve", "-depth", "all")
			checkLevels(t, r.Files, map[string]int{
				"app/Values/Label.php": 0, "app/Components/Widget.php": 1,
				"app/Components/Banner.php": 2, "routes/web.php": 3,
			})
		})
	}
}

func TestPHPOverrideStopsInheritedReceiver(t *testing.T) {
	root := phpProject(t, `return Text::from('hello')->resolve('en');`)
	put(t, root, "app/Components/Banner.php", `<?php namespace App\Components;
class Banner extends Widget {
 public function text() { return 'overridden'; }
 public function render() { return $this->text(); }
}`)
	r := readReport(t, root, "-adapter", "php", "-from", "app/Values/Label.php#Label.resolve", "-depth", "all")
	checkLevels(t, r.Files, map[string]int{"app/Values/Label.php": 0, "app/Components/Widget.php": 1})
}

func TestPHPLateStaticReturn(t *testing.T) {
	root := project(t)
	put(t, root, "base.php", `<?php namespace App;
class Base { public static function late(): ?static {} public static function fixed(): self {} public function resolve() {} }`)
	put(t, root, "child.php", `<?php namespace App;
class Child extends Base {
 public function resolve() {}
 public function forwarded() { return parent::late()?->resolve(); }
}`)
	put(t, root, "late.php", `<?php namespace App; function late() { return Child::late()?->resolve(); }`)
	put(t, root, "fixed.php", `<?php namespace App; function fixed() { $value = Child::fixed(); return $value->resolve(); }`)
	for _, tc := range []struct{ from, caller string }{
		{"base.php#Base.resolve", "fixed.php"},
		{"child.php#Child.resolve", "late.php"},
	} {
		r := readReport(t, root, "-adapter", "php", "-from", tc.from, "-depth", "all")
		path := "base.php"
		if tc.caller == "late.php" {
			path = "child.php"
		}
		checkLevels(t, r.Files, map[string]int{path: 0, tc.caller: 1})
	}
}

func TestPHPReturnTypeWatcher(t *testing.T) {
	root, err := filepath.EvalSymlinks(phpProject(t, `return Factory::make()?->resolve('en');`))
	if err != nil {
		t.Fatal(err)
	}
	factory := func(result string) string {
		return `<?php namespace App\Values;
use App\Values\` + result + ` as Value;
class Factory { public static function make(): ?Value { return null; } }`
	}
	put(t, root, "app/Values/Factory.php", factory("Label"))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	plan, err := loadLayout(root, "php", "")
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
	from := []string{"app/Values/Label.php#Label.resolve"}
	full := map[string]int{"app/Values/Label.php": 0, "app/Components/Widget.php": 1, "app/Components/Banner.php": 2, "routes/web.php": 3}
	r, updated := s.snapshot(from, 8, false)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	checkLevels(t, r.Files, full)
	for _, result := range []string{"Other", "Label", ""} {
		if result == "" {
			if err := os.Remove(filepath.Join(root, "app/Values/Factory.php")); err != nil {
				t.Fatal(err)
			}
		} else {
			put(t, root, "app/Values/Factory.php", factory(result))
		}
		select {
		case <-updated:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		r, updated = s.snapshot(from, 8, true)
		if r.Error != "" {
			t.Fatal(r.Error)
		}
		want := map[string]int{"app/Values/Label.php": 0}
		if result == "Label" {
			want = full
		}
		checkLevels(t, r.Files, want)
	}
}
