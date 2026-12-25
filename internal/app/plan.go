package app

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

// A plan is an explicit checkpoint, not a memoized query. Keep the forecast
// before ranking/limits, so a hidden consumer cannot become a false surprise.
type forecast struct {
	ID    string
	Depth int
	Seeds []string
	Paths []string
}

type planDelta struct {
	Seeds             []string `json:"seeds"`
	Planned           int      `json:"planned"`
	Matched           int      `json:"matched"`
	Outside           []string `json:"outsidePlan,omitempty"`
	NotReached        []string `json:"notReached,omitempty"`
	OmittedOutside    int      `json:"omittedOutsidePlan,omitempty"`
	OmittedNotReached int      `json:"omittedNotReached,omitempty"`
}

func (c *indexCache) savePlan(from []string, depth int, files []impact.File) (string, error) {
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	plan := forecast{ID: hex.EncodeToString(id[:]), Depth: depth, Seeds: from}
	for _, f := range files {
		plan.Paths = append(plan.Paths, f.Path)
	}
	for _, p := range c.live.layout.projects {
		if err := c.prepare(p); err != nil {
			return "", err
		}
		if err := saveSnapshot(c.live.ctx, c.store.Bucket("plan:"+p.prefix), p, c.projects[p].hashes()); err != nil {
			return "", err
		}
	}
	return plan.ID, c.store.Bucket("plan:").Put("forecast", "current", plan)
}

func (c *indexCache) loadPlan(since string) (*forecast, error) {
	var plan forecast
	found, err := c.store.Bucket("plan:").Get("forecast", "current", &plan)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("no saved snapshot for this project and adapter; run plan first")
	}
	if since != "snapshot" && since != plan.ID {
		return nil, fmt.Errorf("snapshot %q does not match the current plan (%s)", since, plan.ID)
	}
	return &plan, nil
}

func (c *indexCache) diff(p *projectRoot) (*changes, error) {
	if err := c.prepare(p); err != nil {
		return nil, err
	}
	return snapshotDiff(c.live.ctx, c.store.Bucket("plan:"+p.prefix), p, c.projects[p].hashes())
}

func (f *forecast) compare(files []impact.File, limit int) *planDelta {
	d := &planDelta{Seeds: f.Seeds, Planned: len(f.Paths)}
	remaining := make(map[string]bool, len(f.Paths))
	for _, p := range f.Paths {
		remaining[p] = true
	}
	for _, file := range files {
		if remaining[file.Path] {
			d.Matched++
			delete(remaining, file.Path)
		} else if limit == 0 || len(d.Outside) < limit {
			d.Outside = append(d.Outside, file.Path)
		} else {
			d.OmittedOutside++
		}
	}
	for _, path := range f.Paths {
		if !remaining[path] {
			continue
		}
		if limit == 0 || len(d.NotReached) < limit {
			d.NotReached = append(d.NotReached, path)
		} else {
			d.OmittedNotReached++
		}
	}
	return d
}

// Resolve a bare name once per plan, across all projects. A path-qualified
// -from avoids scanning every outline, and is required for ambiguous names.
func (c *indexCache) resolveNames(names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	matches := make([]string, len(names))
	for _, p := range c.live.layout.projects {
		if err := c.prepare(p); err != nil {
			return nil, err
		}
		for _, path := range slices.Sorted(maps.Keys(c.projects[p].Files)) {
			doc, err := c.live.symbols(p.prefix + path)
			if err != nil {
				return nil, err
			}
			for i, name := range names {
				for _, sym := range (target{name: name}).matches(doc, nil) {
					if matches[i] != "" {
						return nil, fmt.Errorf("ambiguous symbol %q; use -from file#Class.method", name)
					}
					matches[i] = p.prefix + path + "#" + sym.Name
				}
			}
		}
	}
	for i, path := range matches {
		if path == "" {
			return nil, fmt.Errorf("no declaration for %q", names[i])
		}
	}
	return matches, nil
}

func selector(input string, from, names *[]string) error {
	if input == "" {
		return fmt.Errorf("expected a symbol name")
	}
	if strings.Contains(input, "#") {
		*from = append(*from, input)
	} else {
		*names = append(*names, input)
	}
	return nil
}
