package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Bump when the encoding, filtering or resolution rules in Go change. The
// bundled parsers, language server binary and project config are tracked too.
const indexFormat = 1

type fileStamp struct {
	Size     int64  `json:"s"`
	Modified int64  `json:"m"`
	Changed  int64  `json:"c"`
	Hash     string `json:"h"`
}

type catalog struct {
	Environment string
	Files       map[string]fileStamp
}

type sourceBatch struct {
	paths   []string
	changed map[string][]byte
	removed []string
}

type indexStats struct {
	Path    string `json:"path"`
	Files   int    `json:"files"`
	Updated int    `json:"updated"`
	Reused  int    `json:"reused"`
	Removed int    `json:"removed"`
	Elapsed int64  `json:"elapsedMs"`
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (p *projectRoot) isConfig(path string) bool {
	name := filepath.Base(path)
	if p.configFile(name) || p.configFile(path) {
		return true
	}
	switch name {
	case "package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "composer.lock", ".fvmrc":
		return true
	}
	return (strings.HasPrefix(name, "tsconfig.") || strings.HasPrefix(name, "jsconfig.")) && strings.HasSuffix(name, ".json")
}

// A server or a config can change references in files whose text did not
// change. Hash the small config set every time. Never execute project code.
func environment(p *projectRoot, configs, modules []string) (string, error) {
	h := sha256.New()
	e := json.NewEncoder(h)
	if err := e.Encode(indexFormat); err != nil {
		return "", err
	}
	var bundled bool
	for _, a := range p.adapters {
		bundled = bundled || a.bundledAST
		if a.Command == "" {
			continue
		}
		bin, err := exec.LookPath(a.Command)
		if err != nil {
			continue
		}
		info, err := os.Stat(bin)
		if err != nil {
			return "", err
		}
		if err = e.Encode([]any{bin, info.Size(), info.ModTime().UnixNano(), changeTime(info)}); err != nil {
			return "", err
		}
	}
	if bundled {
		dir := filepath.Dir(astServer())
		entries, err := os.ReadDir(dir)
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".cjs") || entry.Name() == "package-lock.json" {
				configs = append(configs, filepath.Join(dir, entry.Name()))
			}
		}
	}
	// TypeScript may inherit allowJs and module resolution from an installed
	// package. An install can make that config available without touching the
	// lockfile. Track directory and symlink replacement, never walk packages.
	for _, path := range modules {
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		if err = e.Encode([]any{path, info.Mode(), info.ModTime().UnixNano(), changeTime(info)}); err != nil {
			return "", err
		}
	}
	for _, path := range configs {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if err = e.Encode([2]string{path, digest(data)}); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (p *projectRoot) discover(ctx context.Context) (catalog, error) {
	disk := catalog{Files: make(map[string]fileStamp)}
	var configs, modules []string
	usesModules := slices.ContainsFunc(p.adapters, func(a *adapter) bool {
		return !a.bundledAST && (a.supports("typescript") || a.supports("javascript") || a.supports("typescriptreact") || a.supports("javascriptreact"))
	})
	err := filepath.WalkDir(p.root, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if full == p.root {
			return nil
		}
		if usesModules && d.Name() == "node_modules" {
			modules = append(modules, full)
		}
		if d.IsDir() {
			name := d.Name()
			if p.configDir(name) {
				// Dart package resolution lives under the otherwise excluded .dart_tool.
				for _, a := range p.adapters {
					if !slices.Contains(a.ConfigDirs, name) {
						continue
					}
					for _, base := range a.ProjectFiles {
						if filepath.Base(base) != base {
							continue
						}
						file := filepath.Join(full, base)
						st, err := os.Lstat(file)
						if err == nil && st.Mode().IsRegular() {
							configs = append(configs, file)
						} else if err != nil && !os.IsNotExist(err) {
							return err
						}
					}
				}
			}
			if slices.ContainsFunc(p.adapters, func(a *adapter) bool { return len(a.Languages) != 0 && !a.skipDir(name) }) {
				return nil
			}
			// A spec may live under an otherwise excluded directory.
			for path := range p.byFile {
				if within(full, filepath.Join(p.root, path)) {
					return nil
				}
			}
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(p.root, full)
		if err != nil {
			return err
		}
		path := filepath.ToSlash(rel)
		if p.isConfig(path) {
			configs = append(configs, full)
		}
		if p.route(path) == nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		disk.Files[path] = fileStamp{Size: info.Size(), Modified: info.ModTime().UnixNano(), Changed: changeTime(info)}
		return nil
	})
	if err != nil {
		return catalog{}, err
	}
	disk.Environment, err = environment(p, configs, modules)
	return disk, err
}

func reconcile(ctx context.Context, p *projectRoot, previous catalog, stats *indexStats) (catalog, map[*adapter]*sourceBatch, bool, error) {
	current, err := p.discover(ctx)
	if err != nil {
		return catalog{}, nil, false, err
	}
	reset := current.Environment != previous.Environment
	batches := make(map[*adapter]*sourceBatch, len(p.adapters))
	for _, a := range p.adapters {
		batches[a] = &sourceBatch{changed: make(map[string][]byte)}
	}
	dirty := reset
	for path, now := range current.Files {
		a := p.route(path)
		batch := batches[a]
		batch.paths = append(batch.paths, path)
		old := previous.Files[path]
		if !reset && now.Changed != 0 && old.Size == now.Size && old.Modified == now.Modified && old.Changed == now.Changed {
			current.Files[path] = old
			stats.Reused++
			continue
		}
		data, err := readSource(p.root, path)
		if err != nil {
			return catalog{}, nil, false, err
		}
		now.Hash = digest(data)
		current.Files[path] = now
		dirty = dirty || old != now
		if !reset && now.Hash == old.Hash {
			stats.Reused++
			continue
		}
		stats.Updated++
		if !a.bundledAST {
			data = nil
		}
		batch.changed[path] = data
	}
	for path := range previous.Files {
		if _, present := current.Files[path]; present {
			continue
		}
		dirty = true
		stats.Removed++
		if a := p.route(path); a != nil && !reset {
			batches[a].removed = append(batches[a].removed, path)
		}
	}
	for _, batch := range batches {
		slices.Sort(batch.paths)
		slices.Sort(batch.removed)
	}
	stats.Files += len(current.Files)
	return current, batches, dirty, nil
}

func (c catalog) hashes() map[string]string {
	hashes := make(map[string]string, len(c.Files))
	for path, stamp := range c.Files {
		hashes[path] = stamp.Hash
	}
	return hashes
}

func checkCatalog(ctx context.Context, p *projectRoot, expected catalog) error {
	current, err := p.discover(ctx)
	if err != nil {
		return err
	}
	if current.Environment == expected.Environment && len(current.Files) == len(expected.Files) {
		for path, stamp := range current.Files {
			old, ok := expected.Files[path]
			if !ok || stamp.Modified != old.Modified || stamp.Changed != old.Changed || stamp.Size != old.Size {
				return fmt.Errorf("%s changed during indexing; retry the command", path)
			}
		}
		return nil
	}
	return fmt.Errorf("%s changed during indexing; retry the command", p.root)
}
