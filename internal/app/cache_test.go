package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

// Tests of ordinary CLI invocations must neither read nor fill a user's cache.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nuka-index-tests-")
	if err != nil {
		panic(err)
	}
	if err = os.Setenv("NUKA_CACHE_DIR", dir); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func cliJSON[T any](t *testing.T, root, command string, args ...string) T {
	t.Helper()
	var out bytes.Buffer
	if err := Run(context.Background(), append([]string{command, "-root", root}, args...), &out); err != nil {
		t.Fatal(err)
	}
	var v T
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	return v
}

func TestSQLiteReconcile(t *testing.T) {
	root := project(t)
	const utils = "app/utils/math.ts"
	const page = "app/pages/test.vue"
	put(t, root, utils, `export function add(){return 1}; export function sub(){return 2}`)
	put(t, root, page, `<template>{{add()}}</template>`)
	index := func() indexStats { return cliJSON[indexStats](t, root, "index", "-adapter", "nuxt", "-json") }
	query := func(name string) []impact.File {
		return analyze(t, root, "-adapter", "nuxt", "-from", utils+"#"+name)
	}
	if first := index(); first.Files != 2 || first.Updated != 2 {
		t.Fatalf("initial: %+v", first)
	}
	if warm := index(); warm.Reused != 2 || warm.Updated != 0 {
		t.Fatalf("unchanged: %+v", warm)
	}
	checkLevels(t, query("add"), map[string]int{utils: 0, page: 1})
	full := filepath.Join(root, page)
	info, err := os.Stat(full)
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, page, `<template>{{sub()}}</template>`)
	if err := os.Chtimes(full, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	// A failed query must not publish the new catalog without its postings.
	var out bytes.Buffer
	err = Run(context.Background(), []string{"-root", root, "-adapter", "nuxt", "-from", utils + "#missing"}, &out)
	if err == nil || !strings.Contains(err.Error(), "no declaration") {
		t.Fatal(err)
	}
	if next := index(); next.Updated != 1 || next.Reused != 1 {
		t.Fatalf("delta after rollback: %+v", next)
	}
	checkLevels(t, query("add"), map[string]int{utils: 0})
	checkLevels(t, query("sub"), map[string]int{utils: 0, page: 1})
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	if removed := index(); removed.Removed != 1 || removed.Files != 1 {
		t.Fatalf("removed: %+v", removed)
	}
	checkLevels(t, query("sub"), map[string]int{utils: 0})
	put(t, root, "app/pages/new.vue", `<template>{{sub()}}</template>`)
	checkLevels(t, query("sub"), map[string]int{utils: 0, "app/pages/new.vue": 1})
}

func TestSQLiteInstalledTypeScriptConfig(t *testing.T) {
	root := project(t)
	put(t, root, "tsconfig.json", `{"extends":"settings/tsconfig.base","compilerOptions":{"module":"preserve","moduleResolution":"bundler"}}`)
	put(t, root, "price.ts", `export function price() { return 1 }`)
	put(t, root, "cart.mjs", `import {price} from './price'; export const total = price()`)
	from := []string{"-from", "price.ts#price"}
	checkLevels(t, analyze(t, root, from...), map[string]int{"price.ts": 0})
	put(t, root, "node_modules/settings/tsconfig.base.json", `{"compilerOptions":{"allowJs":true}}`)
	checkLevels(t, analyze(t, root, from...), map[string]int{"price.ts": 0, "cart.mjs": 1})
	if err := os.Rename(filepath.Join(root, "node_modules"), filepath.Join(root, "uninstalled")); err != nil {
		t.Fatal(err)
	}
	checkLevels(t, analyze(t, root, from...), map[string]int{"price.ts": 0})
}

func TestSQLitePHPRebind(t *testing.T) {
	root := phpProject(t, `return Factory::make()?->resolve('en');`)
	const file = "app/Values/Factory.php"
	const value = "app/Values/Label.php"
	args := []string{"-adapter", "php", "-from", value + "#Label.resolve"}
	for _, result := range []string{"Label", "Other", "Label", ""} {
		if result == "" {
			if err := os.Remove(filepath.Join(root, file)); err != nil {
				t.Fatal(err)
			}
		} else {
			put(t, root, file, `<?php namespace App\Values; class Factory { public static function make(): ?`+result+` { return null; } }`)
		}
		r := readReport(t, root, args...)
		want := map[string]int{value: 0}
		if result == "Label" {
			want["app/Components/Widget.php"] = 1
			want["app/Components/Banner.php"] = 2
			want["routes/web.php"] = 3
		}
		checkLevels(t, r.Files, want)
		cold := readReport(t, root, append(args, "-no-cache")...)
		if !reflect.DeepEqual(r.Network, cold.Network) {
			t.Fatalf("dispatch differs after %q: %+v / %+v", result, r.Network, cold.Network)
		}
	}
}

func TestSQLitePlanReview(t *testing.T) {
	root := project(t)
	put(t, root, "a.ts", "export function left(){return 1}\n")
	put(t, root, "b.ts", "export function right(){return 2}\n")
	put(t, root, "both.ts", "import {left} from './a';\nimport {right} from './b';\nexport const both=()=>left()+right();")
	originalTree(t, root, "a.ts", "b.ts", "both.ts", "tsconfig.json")
	// The checkpoint includes dirty and untracked files without changing Git.
	put(t, root, "a.ts", "export function left(){return 17}\n")
	put(t, root, "local.ts", "export const local = 1\n")
	b := cliJSON[brief](t, root, "plan", "--symbol", "left", "-depth", "all", "-limit", "1")
	if b.Snapshot == "" || len(b.Items) != 1 || b.Items[0].Path != "both.ts" {
		t.Fatalf("plan: %+v", b)
	}
	if clean := cliJSON[brief](t, root, "review", "--since", b.Snapshot); len(clean.Changes) > 0 || clean.Depth != "all" {
		t.Fatalf("initial dirt included: %+v", clean)
	}
	put(t, root, "a.ts", "export function left(){return 18}\n")
	if err := os.Remove(filepath.Join(root, "b.ts")); err != nil {
		t.Fatal(err)
	}
	put(t, root, "new.ts", "export const extra = 1\n")
	cliJSON[indexStats](t, root, "index", "-json", "-rebuild")
	for _, since := range []string{"snapshot", b.Snapshot} {
		r := cliJSON[report](t, root, "review", "--since", since, "-json")
		if r.Snapshot != b.Snapshot || r.Delta == nil || r.Delta.Matched != 2 || !slices.Equal(r.Delta.Outside, []string{"b.ts", "new.ts"}) {
			t.Fatalf("coverage: %+v", r.Delta)
		}
		checkLevels(t, r.Files, map[string]int{"a.ts": 0, "b.ts": 0, "new.ts": 0, "both.ts": 1})
		if r.Files[3].Score != 200 || len(r.Files[3].Contributors) != 2 {
			t.Fatalf("missing independent contributors: %+v", r.Files)
		}
		if !slices.ContainsFunc(r.Changes[0].Effects, func(e effect) bool { return e.Before != nil && strings.Contains(e.Before.Text, "17") }) {
			t.Fatalf("wrong original text: %+v", r.Changes)
		}
	}
	cliJSON[brief](t, root, "plan", "-from", "a.ts#left")
	var out bytes.Buffer
	err := Run(context.Background(), []string{"review", "-root", root, "--since", b.Snapshot}, &out)
	if err == nil || !strings.Contains(err.Error(), "does not match") || out.Len() != 0 {
		t.Fatalf("replaced plan accepted: %v, %s", err, out.String())
	}
}

func TestSQLiteSnapshotWithoutRepository(t *testing.T) {
	root := project(t)
	put(t, root, "app/utils/quote.ts", "export function quote(){return 1}\n")
	put(t, root, "app/pages/price.vue", `<template>{{quote()}}</template>`)
	cliJSON[report](t, root, "plan", "-adapter", "nuxt", "-from", "app/utils/quote.ts#quote", "-json")
	put(t, root, "app/utils/quote.ts", "export function quote() { return 1 }\n")
	b := cliJSON[brief](t, root, "review", "-adapter", "nuxt", "-since", "snapshot")
	if len(b.Changes) != 1 || b.Changes[0].Kind != "formatting" || len(b.Items) != 0 || b.Delta == nil || !slices.Equal(b.Delta.NotReached, []string{"app/pages/price.vue"}) {
		t.Fatalf("format-only review: %+v", b)
	}
}
