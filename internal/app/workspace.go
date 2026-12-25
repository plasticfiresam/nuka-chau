package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type workspaceConfig struct {
	Name         string            `json:"name"`
	Projects     []projectConfig   `json:"projects"`
	Integrations []json.RawMessage `json:"integrations"`
}

type projectConfig struct {
	ID         string   `json:"id"`
	Root       string   `json:"root"`
	Adapters   []string `json:"adapters"`
	Frameworks []string `json:"frameworks"`
}

// A prefix is part of every public path, but never passed to Git or LSP.
// A single CLI root keeps the original unqualified paths.
type projectRoot struct {
	root, prefix string
	adapters     []*adapter
	byExt        map[string]*adapter
	byFile       map[string]*adapter
}

type layout struct {
	name     string
	projects []*projectRoot
	links    map[endpoint][]binding
}

func resolvePath(base, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(base, name)
}

func loadLayout(root, adapterName, manifest string) (*layout, error) {
	var cfg workspaceConfig
	var dir string
	if manifest == "" {
		cfg.Projects = []projectConfig{{Root: root, Adapters: []string{adapterName}}}
	} else {
		if adapterName != "" || root != "." {
			return nil, fmt.Errorf("use -workspace instead of -root and -adapter")
		}
		data, err := os.ReadFile(manifest)
		if err != nil {
			return nil, err
		}
		if err := decodeConfig(data, &cfg); err != nil {
			return nil, fmt.Errorf("workspace: %w", err)
		}
		if len(cfg.Projects) == 0 {
			return nil, fmt.Errorf("workspace needs at least one project")
		}
		dir = filepath.Dir(manifest)
		if cfg.Name == "" {
			cfg.Name = strings.TrimSuffix(filepath.Base(manifest), filepath.Ext(manifest))
		}
	}
	l := &layout{name: cfg.Name, links: make(map[endpoint][]binding)}
	for _, c := range cfg.Projects {
		if manifest != "" && (c.ID == "" || strings.ContainsAny(c.ID, "/\\#:") || c.ID == "." || c.ID == ".." || c.Root == "") {
			return nil, fmt.Errorf("each project needs a simple id and a root: %q", c.ID)
		}
		p, err := newProject(c, dir)
		if err != nil {
			return nil, fmt.Errorf("project %q: %w", c.ID, err)
		}
		for _, other := range l.projects {
			if p.prefix == other.prefix {
				return nil, fmt.Errorf("duplicate project id %q", c.ID)
			}
			if within(p.root, other.root) || within(other.root, p.root) {
				return nil, fmt.Errorf("overlapping roots %q and %q: use several adapters in one project", p.root, other.root)
			}
		}
		l.projects = append(l.projects, p)
	}
	if l.name == "" {
		l.name = filepath.Base(l.projects[0].root)
	}
	for i, raw := range cfg.Integrations {
		if err := l.integrate(raw); err != nil {
			return nil, fmt.Errorf("integration %d: %w", i+1, err)
		}
	}
	for _, p := range l.projects {
		if len(p.adapters) == 0 {
			return nil, fmt.Errorf("project %s has neither languages nor contracts", p.prefix)
		}
	}
	return l, nil
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func newProject(c projectConfig, dir string) (*projectRoot, error) {
	abs, err := filepath.Abs(resolvePath(dir, c.Root))
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	if stat, err := os.Stat(root); err != nil || !stat.IsDir() {
		return nil, fmt.Errorf("not a directory: %s", root)
	}
	p := &projectRoot{root: root, byExt: make(map[string]*adapter), byFile: make(map[string]*adapter)}
	if c.ID != "" {
		p.prefix = c.ID + "/"
	}
	if c.Adapters == nil {
		c.Adapters = []string{""}
	}
	for _, name := range c.Adapters {
		a, err := loadAdapter(name, root, dir)
		if err != nil {
			return nil, err
		}
		for ext := range a.Languages {
			if prev := p.byExt[ext]; prev != nil {
				return nil, fmt.Errorf("ambiguous extension %s: %s and %s", ext, prev.Name, a.Name)
			}
			p.byExt[ext] = a
		}
		p.adapters = append(p.adapters, a)
	}
	if c.Frameworks == nil {
		for name, rule := range frameworks {
			if slices.ContainsFunc(p.adapters, func(a *adapter) bool { return a.supports(rule.language) }) {
				c.Frameworks = append(c.Frameworks, name)
			}
		}
		slices.Sort(c.Frameworks)
	}
	for _, name := range c.Frameworks {
		rule, ok := frameworks[name]
		if !ok {
			return nil, fmt.Errorf("unknown framework %q", name)
		}
		matched := false
		for _, a := range p.adapters {
			if a.supports(rule.language) {
				a.frameworks = append(a.frameworks, name)
				matched = true
			}
		}
		if !matched {
			return nil, fmt.Errorf("framework %s needs a %s adapter", name, rule.language)
		}
	}
	return p, nil
}

func (l *layout) project(path string) (*projectRoot, string) {
	for _, p := range l.projects {
		if local, ok := strings.CutPrefix(path, p.prefix); ok && filepath.IsLocal(local) && filepath.ToSlash(filepath.Clean(local)) == local {
			return p, local
		}
	}
	return nil, ""
}

func (p *projectRoot) route(path string) *adapter {
	if a := p.byFile[path]; a != nil {
		return a
	}
	if a := p.byExt[filepath.Ext(path)]; a != nil && a.localSource(path) {
		return a
	}
	return nil
}

func (l *layout) accepts(path string) bool {
	p, local := l.project(path)
	return p != nil && p.route(local) != nil
}

func (p *projectRoot) skipDir(name string) bool {
	return skipDir(name) || slices.ContainsFunc(p.adapters, func(a *adapter) bool { return slices.Contains(a.Exclude, name) || slices.Contains(a.ConfigDirs, name) })
}

func (l *layout) names() string {
	var names []string
	for _, p := range l.projects {
		for _, a := range p.adapters {
			if !slices.Contains(names, a.Name) {
				names = append(names, a.Name)
			}
		}
	}
	return strings.Join(names, " · ")
}
