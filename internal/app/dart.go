package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

func dartAdapter(root string) *adapter {
	return &adapter{
		Name:               "Dart / Flutter",
		Command:            dartCommand(root),
		Args:               []string{"language-server", "--protocol=lsp", "--client-id=nuka-chau"},
		Languages:          map[string]string{".dart": "dart"},
		ProjectFiles:       []string{"pubspec.yaml", "pubspec.lock", "analysis_options.yaml", "package_config.json"},
		Exclude:            []string{".fvm", ".gradle", ".symlinks", "Pods", "ephemeral", "build", "dist", "coverage", ".venv", "__pycache__", ".next", ".yarn"},
		ConfigDirs:         []string{".dart_tool"},
		IndexProgressToken: "ANALYZING",
	}
}

// Honor an installed FVM pin without running project-local launchers, invoking
// pub get or asking FVM to download a missing SDK.
func dartCommand(root string) string {
	var pin struct{ Flutter string }
	data, err := os.ReadFile(filepath.Join(root, ".fvmrc"))
	if err != nil || json.Unmarshal(data, &pin) != nil || !filepath.IsLocal(pin.Flutter) ||
		filepath.Base(pin.Flutter) != pin.Flutter || pin.Flutter == "." {
		return "dart"
	}
	cache := os.Getenv("FVM_CACHE_PATH")
	if cache == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "dart"
		}
		cache = filepath.Join(home, "fvm", "versions")
	}
	bin := filepath.Join(cache, pin.Flutter, "bin", "cache", "dart-sdk", "bin", "dart")
	if info, err := os.Stat(bin); filepath.IsAbs(bin) && err == nil && info.Mode().IsRegular() {
		return bin
	}
	return "dart"
}

// Dart already qualifies named constructors and reports the unnamed one with
// the class name. Use Dart's tear-off syntax so #Class and #Class.new differ.
func dartDeclaration(prefix string, s *symbol) bool {
	if s.Kind == 9 {
		if s.Name+"." == prefix {
			s.Name = "new"
		} else {
			s.Name = strings.TrimPrefix(s.Name, prefix)
		}
	}
	return true
}
