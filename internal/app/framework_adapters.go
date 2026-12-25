package app

import (
	"os"
	"path/filepath"
	"runtime"
)

// Resolve the bundled adapter relative to the real executable, not its symlink
// or the project under analysis. go run needs an absolute source path instead.
func astServer() string {
	bin, _ := os.Executable()
	if real, err := filepath.EvalSymlinks(bin); err == nil {
		bin = real
	}
	path := filepath.Join(filepath.Dir(bin), "adapters", "server.cjs")
	if _, err := os.Stat(path); err == nil {
		return path
	}
	if _, src, _, ok := runtime.Caller(0); ok && filepath.IsAbs(src) {
		return filepath.Join(filepath.Dir(src), "..", "..", "adapters", "server.cjs")
	}
	return path
}

func phpAdapter(_ string) *adapter {
	return &adapter{Name: "PHP / Laravel", Command: "node", Args: []string{astServer(), "php", "--stdio"},
		Languages: map[string]string{".php": "php"}, ProjectFiles: []string{"composer.json"},
		Exclude: []string{"vendor", "storage", "node_modules", "cache", "public", ".idea", ".artifacts"}, bundledAST: true}
}

func reactNativeAdapter(root string) *adapter {
	a := typescriptAdapter(root)
	a.Name = "React Native / Expo"
	a.nestedConfig = true
	a.Exclude = []string{".expo", ".gradle", "Pods", "android", "ios", "web-build"}
	return a
}

func nuxtAdapter(_ string) *adapter {
	return &adapter{Name: "Nuxt / Vue", Command: "node", Args: []string{astServer(), "nuxt", "--stdio"},
		Languages:    map[string]string{".vue": "vue", ".ts": "typescript", ".tsx": "typescriptreact", ".js": "javascript", ".mjs": "javascript"},
		ProjectFiles: []string{"nuxt.config.ts", "tsconfig.json"}, Exclude: []string{".nuxt", ".output", ".gates", ".design", ".storybook", "storybook-static", "public", "design", ".artifacts", ".pnpm-store"}, bundledAST: true}
}
