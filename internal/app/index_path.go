package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Keep different checkouts and adapter selections apart, even when they
// share a Git object database or happen to have identical file names.
func indexPath(dir string, l *layout) (string, error) {
	if dir == "" {
		root, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(root, "nuka-chau")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	e := json.NewEncoder(h)
	for _, p := range l.projects {
		if err := e.Encode([]any{p.root, p.prefix, p.byFile}); err != nil {
			return "", err
		}
		for _, a := range p.adapters {
			if err := e.Encode([]any{a, a.frameworks}); err != nil {
				return "", err
			}
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%x", h.Sum(nil)[:16]), "index.sqlite"), nil
}
