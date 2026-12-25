package app

import "testing"

func TestLaravelRoute(t *testing.T) {
	root := t.TempDir()
	put(t, root, "app/Price.php", `<?php namespace App; class Price { public static function total() { return 12; } }`)
	put(t, root, "app/Cart.php", `<?php namespace App; class Cart { public function get() { return Price::total(); } }`)
	put(t, root, "app/Http/Show.php", `<?php namespace App\Http; use App\Cart as Basket;
class Show { public function __construct(private Basket $cart) {} public function show() { return $this->cart->get(); } }`)
	put(t, root, "routes/api.php", `<?php use App\Http\Show; Route::get('/cart', [Show::class, 'show']);`)
	put(t, root, "app/Other.php", `<?php namespace Other; class Price { public static function total() {} } class Buyer { public function get() {return Price::total();} }`)
	put(t, root, "vendor/ignored.php", `<?php namespace App; Price::total();`)
	r := readReport(t, root, "-adapter", "php", "-from", "app/Price.php#Price.total", "-depth", "all")
	checkLevels(t, r.Files, map[string]int{"app/Price.php": 0, "app/Cart.php": 1, "app/Http/Show.php": 2, "routes/api.php": 3})
}

func TestNuxtComponentImports(t *testing.T) {
	root := t.TempDir()
	put(t, root, "shared/cart.ts", `export const total = (n: number) => n*100;`)
	put(t, root, "app/components/ui/Card.vue", `<script setup lang="ts">
import {total as amount} from '~~/shared/cart'
const price = amount(2)
</script>
<template><strong>{{ price }}</strong></template>`)
	put(t, root, "app/components/Panel.vue", `<template><UiCard /></template>`)
	put(t, root, "app/pages/cart.vue", `<script setup lang="ts">import Cart from '~/components/Panel.vue'</script>
<template><Cart/></template>`)
	put(t, root, "app/pages/other.vue", `<template><span>UiCard total</span></template>`)
	put(t, root, ".nuxt/page.vue", `<template><UiCard/></template>`)
	r := readReport(t, root, "-adapter", "nuxt", "-from", "shared/cart.ts#total", "-depth", "all")
	checkLevels(t, r.Files, map[string]int{"shared/cart.ts": 0, "app/components/ui/Card.vue": 1, "app/components/Panel.vue": 2, "app/pages/cart.vue": 3})
}

func TestReactNativeWorkspace(t *testing.T) {
	root := t.TempDir()
	put(t, root, "apps/client/tsconfig.json", `{"compilerOptions":{"jsx":"preserve","module":"esnext","moduleResolution":"bundler"},"include":["src"]}`)
	put(t, root, "apps/client/src/Price.tsx", `export function Price(){return <span />}`)
	put(t, root, "apps/client/src/Cart.tsx", `import {Price as Label} from './Price'; export function Cart(){return <Label/>}`)
	r := readReport(t, root, "-adapter", "react-native", "-from", "apps/client/src/Price.tsx#Price")
	checkLevels(t, r.Files, map[string]int{"apps/client/src/Price.tsx": 0, "apps/client/src/Cart.tsx": 1})
}
