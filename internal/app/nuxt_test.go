package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestNuxtComposableChain(t *testing.T) {
	root := project(t)
	put(t, root, "app/utils/itemCount.ts", `export function itemCount(n: number) { return n + 1; }`)
	put(t, root, "app/stores/cart.ts", `import { itemCount } from '~/utils/itemCount';
export const useBasketStore = () => ({ quantity: itemCount(2) });`)
	put(t, root, "app/composables/useItemCount.ts", `import { useBasketStore } from '~/stores/cart';
export const useItemCount = () => useBasketStore().quantity;`)
	put(t, root, "app/composables/useBasket.ts", `import { useBasketStore } from '~/stores/cart';
export const useBasket = () => useBasketStore().quantity;`)
	put(t, root, "app/pages/items.vue", `<script setup lang="ts">
const quantities = useItemCount();
</script><template>{{ quantities }}</template>`)
	put(t, root, "app/pages/basket.vue", `<script setup lang="ts">
import { useBasket as cart } from '#imports';
const quantities = cart();
</script><template>{{ quantities }}</template>`)
	put(t, root, "app/pages/template.vue", `<template><span :title="useBasket()">{{ useItemCount() }}</span></template>`)
	put(t, root, "app/pages/direct.vue", `<script setup lang="ts">
import { useBasket as cart } from '~/composables/useBasket';
const quantities = cart();
</script>`)
	r := readReport(t, root, "-adapter", "nuxt", "-from", "app/utils/itemCount.ts#itemCount", "-depth", "all")
	checkLevels(t, r.Files, map[string]int{
		"app/utils/itemCount.ts":          0,
		"app/stores/cart.ts":              1,
		"app/composables/useItemCount.ts": 2,
		"app/composables/useBasket.ts":    2,
		"app/pages/items.vue":             3,
		"app/pages/basket.vue":            3,
		"app/pages/template.vue":          3,
		"app/pages/direct.vue":            3,
	})
}

func TestNuxtExportedBindings(t *testing.T) {
	root := project(t)
	put(t, root, "shared/quantity.ts", `export function quantity() { return 2; }`)
	cases := []struct {
		file, source string
		names        []string
	}{
		{"app/composables/function.ts", `export function useFunction() { return quantity(); }`, []string{"useFunction"}},
		{"app/composables/variables.ts", `export const useArrow = () => quantity(), useValue = quantity(); export let useMutable = quantity(); export var useLegacy = quantity();`, []string{"useArrow", "useValue", "useMutable", "useLegacy"}},
		{"app/utils/object.ts", `export const { value: useObject, nested: { useNested }, ...useRest } = { value: () => quantity(), nested: { useNested: () => quantity() }, other: quantity() };`, []string{"useObject", "useNested", "useRest"}},
		{"app/composables/array.ts", `export const [useArray, , ...useArrayRest] = [() => quantity(), quantity(), () => quantity()];`, []string{"useArray", "useArrayRest"}},
		{"app/utils/default.ts", `export const { useDefault = () => quantity(), nested: { useNestedDefault } = { useNestedDefault: () => quantity() } } = {};`, []string{"useDefault", "useNestedDefault"}},
		{"app/utils/aliases.ts", `const local = () => quantity(); export { local as useAlias };`, []string{"useAlias"}},
		{"app/utils/reexport.ts", `export { quantity as useReexport } from '~~/shared/quantity';`, []string{"useReexport"}},
	}
	want := map[string]int{"shared/quantity.ts": 0}
	for _, c := range cases {
		put(t, root, c.file, "import { quantity } from '~~/shared/quantity';\n"+c.source)
		want[c.file] = 1
		for _, name := range c.names {
			page := "app/pages/" + name + ".vue"
			put(t, root, page, `<script setup lang="ts">import { `+name+` as value } from '#imports'; const result = value();</script><template>{{ result }}</template>`)
			want[page] = 2
		}
	}
	r := readReport(t, root, "-adapter", "nuxt", "-from", "shared/quantity.ts#quantity", "-depth", "all")
	checkLevels(t, r.Files, want)
}

func TestNuxtAutoImportShadows(t *testing.T) {
	root := project(t)
	put(t, root, "app/composables/cart.ts", `export const useItemCount = () => 1;`)
	put(t, root, "app/pages/real.vue", `<script setup lang="ts">
const local = (useItemCount: () => number) => useItemCount();
const value = useItemCount();
</script>`)
	cases := map[string]string{
		"local":          `const useItemCount = () => 2; const value = useItemCount();`,
		"function":       `function useItemCount() { return 2; } const value = useItemCount();`,
		"parameter":      `const local = (useItemCount: () => number) => useItemCount();`,
		"object":         `const local = ({ useItemCount }) => useItemCount();`,
		"bindingKey":     `const { useItemCount: local } = source; const value = local();`,
		"array":          `const local = ([useItemCount]) => useItemCount();`,
		"block":          `function local() { const { value: useItemCount } = source; return useItemCount(); }`,
		"nestedFunction": `function local() { function useItemCount() { return 2; } return useItemCount(); }`,
		"import":         `import { value as useItemCount } from 'other-package'; const value = useItemCount();`,
		"namespace":      `import * as useItemCount from 'other-package'; const value = useItemCount();`,
		"namespaceParam": `import * as imports from '#imports'; const local = (imports) => imports.useItemCount();`,
		"explicit":       `import { useItemCount } from '~/other/cart'; const value = useItemCount();`,
	}
	for name, source := range cases {
		put(t, root, "app/pages/"+name+".vue", `<script setup lang="ts">`+source+`</script>`)
	}
	put(t, root, "app/composables/private.ts", `const useBasket = () => 2;`)
	put(t, root, "app/pages/private.vue", `<template>{{ useBasket() }}</template>`)
	put(t, root, "shared/notAutoImported.ts", `export const useBasket = () => 3;`)
	put(t, root, "app/pages/unrelated.vue", `<template>{{ useItemCountText }}</template>`)
	r := readReport(t, root, "-adapter", "nuxt", "-from", "app/composables/cart.ts#useItemCount", "-depth", "all")
	checkLevels(t, r.Files, map[string]int{"app/composables/cart.ts": 0, "app/pages/real.vue": 1})
	for _, file := range []string{"app/composables/private.ts", "shared/notAutoImported.ts"} {
		r = readReport(t, root, "-adapter", "nuxt", "-from", file+"#useBasket", "-depth", "all")
		checkLevels(t, r.Files, map[string]int{file: 0})
	}
}

func TestNuxtLiveExports(t *testing.T) {
	root, err := filepath.EvalSymlinks(project(t))
	if err != nil {
		t.Fatal(err)
	}
	const file = "app/composables/useBasket.ts"
	const declaration = `const useBasket = () => 2;`
	put(t, root, file, "export "+declaration)
	put(t, root, "app/pages/auto.vue", `<template>{{ useBasket() }}</template>`)
	put(t, root, "app/pages/alias.vue", `<script setup lang="ts">import { useBasket as cart } from '#imports'; const value = cart();</script>`)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	plan, err := loadLayout(root, "nuxt", "")
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(ctx, plan, "HEAD")
	defer s.close()
	from := []string{file + "#useBasket"}
	check := func(want map[string]int) {
		t.Helper()
		r, _ := s.snapshot(from, 3, true)
		if r.Error != "" {
			t.Fatal(r.Error)
		}
		checkLevels(t, r.Files, want)
	}
	visible := map[string]int{file: 0, "app/pages/auto.vue": 1, "app/pages/alias.vue": 1}
	check(visible)
	for _, source := range []string{declaration, "export " + declaration, declaration + "\nexport { useBasket };", declaration} {
		put(t, root, file, source)
		s.invalidate(map[string]bool{file: true}, false, time.Now(), nil)
		if source == declaration {
			check(map[string]int{file: 0})
		} else {
			check(visible)
		}
	}
}
