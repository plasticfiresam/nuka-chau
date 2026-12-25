package app

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/plasticfiresam/nuka-chau/internal/index"
)

// Only the watch session receives notifications and pins additional overlays.
// A one-shot graph is created after its complete overlay is known.
type immutableIndex struct{}

func (immutableIndex) close() {}
func (immutableIndex) pin(string, string) error {
	return fmt.Errorf("cannot pin an open snapshot index")
}
func (immutableIndex) refresh(map[string]bool) error {
	return fmt.Errorf("cannot refresh a one-shot index")
}

type indexCache struct {
	store    *index.Store
	live     *graph
	projects map[*projectRoot]catalog
	stats    indexStats
}

func startCache(s *session, dir string, rebuild bool) (*indexCache, error) {
	path, err := indexPath(dir, s.plan)
	if err != nil {
		return nil, err
	}
	store, err := index.Open(s.ctx, path)
	if err != nil {
		return nil, fmt.Errorf("open SQLite index %s: %w (use -no-cache for direct analysis)", path, err)
	}
	if rebuild {
		if err = store.Rebuild(); err != nil {
			store.Close()
			return nil, err
		}
	}
	c := &indexCache{store: store, live: s.live, projects: make(map[*projectRoot]catalog), stats: indexStats{Path: path}}
	s.live.cache = c
	return c, nil
}

func (c *indexCache) adapterBucket(p *projectRoot, a *adapter) *index.Bucket {
	return c.store.Bucket(p.prefix + strconv.Itoa(slices.Index(p.adapters, a)))
}

func openCached(ctx context.Context, p *projectRoot, a *adapter, overlay map[string]string, bucket *index.Bucket, batch sourceBatch) (sourceIndex, error) {
	switch {
	case a.bundledAST:
		return openASTCache(ctx, a, bucket, batch)
	case len(a.Languages) == 0:
		if len(batch.changed)+len(batch.removed) > 0 {
			if err := bucket.Clear("contracts"); err != nil {
				return nil, err
			}
		}
		return &contractIndex{root: p.root, overlay: overlay, bucket: bucket}, nil
	default:
		return openLSPCache(ctx, p.root, a, overlay, bucket, batch)
	}
}

// Synchronize all adapters of a root together: the catalog must not mark a
// file current until its reverse postings have also been updated.
func (c *indexCache) prepare(p *projectRoot) error {
	if _, ok := c.projects[p]; ok {
		return nil
	}
	meta := c.store.Bucket("catalog")
	var prev catalog
	if _, err := meta.Get("manifest", p.prefix, &prev); err != nil {
		return err
	}
	cur, batches, dirty, err := reconcile(c.live.ctx, p, prev, &c.stats)
	if err != nil {
		return err
	}
	for _, a := range p.adapters {
		b := c.adapterBucket(p, a)
		if prev.Environment != "" && cur.Environment != prev.Environment {
			if err := b.Reset(); err != nil {
				return err
			}
		}
		idx, err := openCached(c.live.ctx, p, a, nil, b, *batches[a])
		if err != nil {
			return err
		}
		c.live.indexes[a] = idx
	}
	if dirty {
		if err := meta.Put("manifest", p.prefix, cur); err != nil {
			return err
		}
	}
	c.projects[p] = cur
	return nil
}

func (c *indexCache) open(g *graph, p *projectRoot, a *adapter) (sourceIndex, error) {
	if err := c.prepare(p); err != nil {
		return nil, err
	}
	if g == c.live {
		return g.indexes[a], nil
	}
	// Copy-on-write for the previous revision. A path absent from the live
	// catalog may be a deletion; an empty overlay masks an added document.
	overlay := g.overlay[a]
	batch := sourceBatch{changed: make(map[string][]byte, len(overlay))}
	for path, text := range overlay {
		batch.changed[path] = []byte(text)
	}
	for path := range c.projects[p].Files {
		if _, ok := overlay[path]; !ok && p.route(path) == a {
			batch.paths = append(batch.paths, path)
		}
	}
	for path := range overlay {
		batch.paths = append(batch.paths, path)
	}
	slices.Sort(batch.paths)
	return openCached(g.ctx, p, a, overlay, c.adapterBucket(p, a).Overlay(), batch)
}

// LSP has no bulk reference API. Warm document outlines explicitly, then
// populate reference lists on demand from the real server, including Flutter.
func (c *indexCache) warm() error {
	for _, p := range c.live.layout.projects {
		if err := c.prepare(p); err != nil {
			return err
		}
		for _, path := range slices.Sorted(maps.Keys(c.projects[p].Files)) {
			a := p.route(path)
			if a.bundledAST {
				continue
			}
			if _, err := c.live.indexes[a].symbols(path); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *indexCache) commit() error {
	if c.store.Dirty() {
		for p, expected := range c.projects {
			if err := checkCatalog(c.live.ctx, p, expected); err != nil {
				return err
			}
		}
	}
	return c.store.Commit()
}
