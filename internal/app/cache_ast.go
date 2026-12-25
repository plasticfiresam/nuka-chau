package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/plasticfiresam/nuka-chau/internal/index"
)

// Declaration keys are parser bindings, not qualified outline names. In
// particular, one Nuxt declaration can have local, default and auto-import keys.
type astDeclaration struct {
	At   position `json:"at"`
	Keys []string `json:"keys"`
}

type astDocument struct {
	Symbols      []symbol         `json:"symbols,omitempty"`
	Declarations []astDeclaration `json:"declarations,omitempty"`
	RefKeys      []string         `json:"refKeys,omitempty"`
	Error        string           `json:"error,omitempty"`
}

type astPosting struct {
	Path string   `json:"path"`
	At   position `json:"at"`
}

type astParsedDocument struct {
	astDocument
	Path     string                `json:"path"`
	Postings map[string][]position `json:"postings"`
	Summary  json.RawMessage       `json:"summary"`
}

type astCacheIndex struct {
	immutableIndex
	lang *adapter
	db   *index.Bucket
	docs map[string]*astDocument
	refs map[*symbol]uses
}

func openASTCache(ctx context.Context, a *adapter, db *index.Bucket, batch sourceBatch) (sourceIndex, error) {
	if !a.bundledAST || len(a.Args) < 2 || (a.Args[1] != "php" && a.Args[1] != "nuxt") {
		return nil, fmt.Errorf("%s: unsupported bundled AST adapter", a.Name)
	}
	index := &astCacheIndex{lang: a, db: db, docs: make(map[string]*astDocument), refs: make(map[*symbol]uses)}
	if err := index.update(ctx, batch, a.Args[1]); err != nil {
		return nil, fmt.Errorf("%s: AST cache: %w", a.Name, err)
	}
	return index, nil
}

func (w *astCacheIndex) update(ctx context.Context, batch sourceBatch, kind string) error {
	if len(batch.changed) == 0 && len(batch.removed) == 0 {
		return nil
	}
	type changedDocument struct {
		Path string `json:"path"`
		Text string `json:"text"`
	}
	type savedSummary struct {
		Path    string          `json:"path"`
		Summary json.RawMessage `json:"summary"`
	}
	input := struct {
		Changed   []changedDocument `json:"changed"`
		Summaries []savedSummary    `json:"summaries,omitempty"`
	}{Changed: make([]changedDocument, 0, len(batch.changed))}
	touched := make(map[string]bool, len(batch.changed)+len(batch.removed))
	for _, path := range batch.paths {
		if data, ok := batch.changed[path]; ok {
			input.Changed = append(input.Changed, changedDocument{path, string(data)})
			touched[path] = true
		}
	}
	for _, path := range batch.removed {
		touched[path] = true
	}
	if kind == "php" {
		for _, path := range batch.paths {
			if touched[path] {
				continue
			}
			var summary json.RawMessage
			found, err := w.db.Get("ast-summary", path, &summary)
			if err != nil {
				return err
			}
			if found {
				input.Summaries = append(input.Summaries, savedSummary{path, summary})
			}
		}
	}
	data, err := json.Marshal(input)
	if err != nil {
		return err
	}
	dir := filepath.Dir(astServer())
	cmd := exec.CommandContext(ctx, w.lang.Command, filepath.Join(dir, "index.cjs"), kind)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(data)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err = cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("index.cjs: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var output struct {
		Documents []astParsedDocument     `json:"documents"`
		Dispatch  map[string][]astPosting `json:"dispatch"`
	}
	if err := json.Unmarshal(data, &output); err != nil {
		return fmt.Errorf("index.cjs output: %w", err)
	}

	// Only postings belonging to touched documents are replaced. Keeping the
	// keys in each document avoids reading unrelated reverse-index entries.
	keys := make(map[string]bool)
	for path := range touched {
		var old astDocument
		if _, err := w.db.Get("ast-doc", path, &old); err != nil {
			return err
		}
		for _, key := range old.RefKeys {
			keys[key] = true
		}
	}
	added := make(map[string][]astPosting)
	for i := range output.Documents {
		doc := &output.Documents[i]
		for key, positions := range doc.Postings {
			keys[key] = true
			doc.RefKeys = append(doc.RefKeys, key)
			for _, at := range positions {
				added[key] = append(added[key], astPosting{doc.Path, at})
			}
		}
		slices.Sort(doc.RefKeys)
	}
	for key := range keys {
		var old []astPosting
		if _, err := w.db.Get("ast-refs", key, &old); err != nil {
			return err
		}
		postings := make([]astPosting, 0, len(old)+len(added[key]))
		for _, posting := range old {
			if !touched[posting.Path] {
				postings = append(postings, posting)
			}
		}
		postings = append(postings, added[key]...)
		sortASTPostings(postings)
		if !slices.Equal(old, postings) {
			if err := w.storePostings("ast-refs", key, postings); err != nil {
				return err
			}
		}
	}
	for _, path := range batch.removed {
		if err := w.db.Drop("ast-doc", path); err != nil {
			return err
		}
		if kind == "php" {
			if err := w.db.Drop("ast-summary", path); err != nil {
				return err
			}
		}
	}
	for _, doc := range output.Documents {
		if err := w.db.Put("ast-doc", doc.Path, doc.astDocument); err != nil {
			return err
		}
		if kind == "php" {
			if len(doc.Summary) == 0 || bytes.Equal(doc.Summary, []byte("null")) {
				if err := w.db.Drop("ast-summary", doc.Path); err != nil {
					return err
				}
			} else if err := w.db.Put("ast-summary", doc.Path, doc.Summary); err != nil {
				return err
			}
		}
	}
	if kind == "php" {
		return w.updateDispatch(output.Dispatch)
	}
	return nil
}

func sortASTPostings(postings []astPosting) {
	slices.SortFunc(postings, func(a, b astPosting) int {
		if a.Path != b.Path {
			return strings.Compare(a.Path, b.Path)
		}
		return a.At.compare(b.At)
	})
}

func (w *astCacheIndex) storePostings(space, key string, postings []astPosting) error {
	if len(postings) == 0 {
		return w.db.Drop(space, key)
	}
	return w.db.Put(space, key, postings)
}

func (w *astCacheIndex) updateDispatch(dispatch map[string][]astPosting) error {
	var oldKeys []string
	if _, err := w.db.Get("ast-meta", "dispatch-keys", &oldKeys); err != nil {
		return err
	}
	keys := make(map[string]bool, len(oldKeys)+len(dispatch))
	for _, key := range oldKeys {
		keys[key] = true
	}
	newKeys := make([]string, 0, len(dispatch))
	for key := range dispatch {
		keys[key] = true
		newKeys = append(newKeys, key)
	}
	for key := range keys {
		var old []astPosting
		if _, err := w.db.Get("ast-dispatch", key, &old); err != nil {
			return err
		}
		postings := dispatch[key]
		sortASTPostings(postings)
		if !slices.Equal(old, postings) {
			if err := w.storePostings("ast-dispatch", key, postings); err != nil {
				return err
			}
		}
	}
	slices.Sort(newKeys)
	if !slices.Equal(oldKeys, newKeys) {
		return w.db.Put("ast-meta", "dispatch-keys", newKeys)
	}
	return nil
}

func (w *astCacheIndex) document(path string) (*astDocument, error) {
	if doc, ok := w.docs[path]; ok {
		return doc, nil
	}
	doc := new(astDocument)
	found, err := w.db.Get("ast-doc", path, doc)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &os.PathError{Op: "index", Path: path, Err: os.ErrNotExist}
	}
	doc.Symbols = w.lang.declarations(doc.Symbols, path, "")
	w.docs[path] = doc
	return doc, nil
}

func (w *astCacheIndex) symbols(path string) ([]symbol, error) {
	doc, err := w.document(path)
	if err != nil {
		return nil, err
	}
	if doc.Error != "" {
		return nil, fmt.Errorf("%s", doc.Error)
	}
	return doc.Symbols, nil
}

func (w *astCacheIndex) references(s *symbol) (uses, error) {
	if refs, ok := w.refs[s]; ok {
		return refs, nil
	}
	doc, err := w.document(s.path)
	if err != nil {
		return uses{}, err
	}
	if doc.Error != "" {
		return uses{}, fmt.Errorf("%s#%s: %s", s.path, s.Name, doc.Error)
	}
	var keys []string
	for _, declaration := range doc.Declarations {
		if declaration.At == s.SelectionRange.Start {
			keys = declaration.Keys
			break
		}
	}
	refs := uses{kind: "reference"}
	for _, key := range keys {
		for _, space := range []string{"ast-refs", "ast-dispatch"} {
			if space == "ast-dispatch" && w.lang.Args[1] != "php" {
				continue
			}
			var postings []astPosting
			if _, err := w.db.Get(space, key, &postings); err != nil {
				return uses{}, err
			}
			for _, posting := range postings {
				if posting.Path == s.path && s.SelectionRange.contains(posting.At) {
					continue
				}
				end := posting.At
				end.Character++
				refs.locations = append(refs.locations, reference{path: posting.Path, Range: span{Start: posting.At, End: end}})
			}
		}
	}
	slices.SortFunc(refs.locations, func(a, b reference) int {
		if a.path != b.path {
			return strings.Compare(a.path, b.path)
		}
		return a.Range.Start.compare(b.Range.Start)
	})
	w.refs[s] = refs
	return refs, nil
}
