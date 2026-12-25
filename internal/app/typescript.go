package app

func typescriptAdapter(_ string) *adapter {
	return &adapter{
		constructorFlow: true,
		Name:            "TypeScript 7", Command: "tsc", Args: []string{"--lsp", "--stdio"},
		Languages: map[string]string{
			".ts": "typescript", ".mts": "typescript", ".cts": "typescript", ".tsx": "typescriptreact",
			".js": "javascript", ".mjs": "javascript", ".cjs": "javascript", ".jsx": "javascriptreact",
		},
		ProjectFiles: []string{"tsconfig.json", "jsconfig.json"},
		Options:      object{"disableAutomaticTypingAcquisition": true},
	}
}

func tsDeclaration(_ string, s *symbol) bool {
	// Import bindings are references, not new declarations to propagate.
	return s.Kind != 13 || s.Range.End != s.SelectionRange.End
}
