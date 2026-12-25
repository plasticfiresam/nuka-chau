package app

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

func (p *projectRoot) configDir(name string) bool {
	return slices.ContainsFunc(p.adapters, func(a *adapter) bool { return slices.Contains(a.ConfigDirs, name) })
}

func (p *projectRoot) configFile(name string) bool {
	return name == ".gitignore" || slices.ContainsFunc(p.adapters, func(a *adapter) bool { return slices.Contains(a.ProjectFiles, name) })
}

func (p *projectRoot) watchDirs(w *fsnotify.Watcher, root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if path != p.root && p.skipDir(d.Name()) {
			// Package resolution can change inside a generated directory. Watch
			// its metadata, never recursively subscribe to build products.
			if p.configDir(d.Name()) {
				if err := w.Add(path); err != nil {
					return err
				}
			}
			return filepath.SkipDir
		}
		return w.Add(path)
	})
}

func (s *session) watch() (*fsnotify.Watcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	metadata := make(map[string]*projectRoot)
	for _, p := range s.plan.projects {
		if err := p.watchDirs(w, p.root); err != nil {
			w.Close()
			return nil, err
		}
		// In linked worktrees HEAD and shared branch refs live in different dirs.
		dirs, err := git(s.ctx, p.root, nil, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
		if err != nil {
			continue // a manual analysis can target a non-Git project
		}
		for _, dir := range strings.Split(strings.TrimSpace(string(dirs)), "\n") {
			if metadata[dir] != nil {
				continue
			}
			metadata[dir] = p
			if err := w.Add(dir); err != nil {
				w.Close()
				return nil, err
			}
			if err := p.watchDirs(w, filepath.Join(dir, "refs")); err != nil && !os.IsNotExist(err) {
				w.Close()
				return nil, err
			}
		}
	}
	go s.observe(w, metadata)
	return w, nil
}

type fileBatch struct {
	paths map[string]bool
	reset bool
}

func (s *session) collect(w *fsnotify.Watcher, metadata map[string]*projectRoot, event fsnotify.Event, batch *fileBatch) (bool, error) {
	if !event.Has(fsnotify.Write | fsnotify.Create | fsnotify.Rename | fsnotify.Remove) {
		return false, nil
	}
	name := filepath.Base(event.Name)
	for dir, p := range metadata {
		if !strings.HasPrefix(event.Name, dir+string(filepath.Separator)) {
			continue
		}
		if strings.HasSuffix(name, ".lock") {
			return false, nil
		}
		if event.Has(fsnotify.Create) {
			if info, err := os.Lstat(event.Name); err == nil && info.IsDir() && (name == "refs" || strings.Contains(event.Name, "/refs/")) {
				return true, p.watchDirs(w, event.Name)
			}
		}
		return name == "HEAD" || name == "index" || name == "packed-refs" || strings.Contains(event.Name, "/refs/"), nil
	}
	for _, p := range s.plan.projects {
		rel, err := filepath.Rel(p.root, event.Name)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		if p.configFile(name) {
			batch.reset = true
			return true, nil
		}
		if p.configDir(filepath.Base(filepath.Dir(event.Name))) {
			return false, nil
		}
		if event.Has(fsnotify.Create) {
			if info, err := os.Lstat(event.Name); err == nil && info.IsDir() {
				if p.skipDir(name) && !p.configDir(name) {
					return false, nil
				}
				batch.reset = true
				return true, p.watchDirs(w, event.Name)
			}
		}
		path := filepath.ToSlash(rel)
		if p.route(path) != nil {
			batch.paths[p.prefix+path] = true
			return true, nil
		}
		if event.Has(fsnotify.Remove|fsnotify.Rename) && (p.configDir(name) || filepath.Ext(name) == "") {
			batch.reset = true
			return true, nil
		}
		break
	}
	return false, nil
}

func (s *session) observe(w *fsnotify.Watcher, metadata map[string]*projectRoot) {
	batch := fileBatch{paths: make(map[string]bool)}
	var first time.Time
	var tick <-chan time.Time
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			s.invalidate(nil, true, time.Now(), err)
		case event, ok := <-w.Events:
			if !ok {
				return
			}
			changed, err := s.collect(w, metadata, event, &batch)
			if err != nil {
				s.invalidate(nil, true, time.Now(), err)
				continue
			}
			if !changed {
				continue
			}
			if tick == nil {
				first = time.Now()
			}
			// Coalesce atomic saves, but don't postpone a busy project forever.
			timer.Reset(min(75*time.Millisecond, time.Until(first.Add(300*time.Millisecond))))
			tick = timer.C
		case <-tick:
			s.invalidate(batch.paths, batch.reset, first, nil)
			clear(batch.paths)
			tick, batch.reset = nil, false
		}
	}
}

func (s *session) invalidate(paths map[string]bool, reset bool, first time.Time, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !reset {
		err = s.live.refresh(paths)
	}
	if reset || err != nil {
		s.close()
	}
	s.watchErr, s.lastChanged = err, first
	close(s.updated)
	s.updated = make(chan struct{})
}
