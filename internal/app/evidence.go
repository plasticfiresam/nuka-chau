package app

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

type operation struct {
	fragment
	Operation string `json:"operation"`
}

type argument struct {
	Callee   string `json:"callee"`
	Position int    `json:"position"`
}

type fieldFlow struct {
	fragment
	Path       string        `json:"path"`
	Name       string        `json:"name"`
	References []impact.Step `json:"references,omitempty"`
}

type evidence struct {
	Operation string      `json:"operation,omitempty"`
	Argument  *argument   `json:"argument,omitempty"`
	Signature string      `json:"signature,omitempty"`
	Calls     []string    `json:"calls,omitempty"`
	Uses      []operation `json:"uses,omitempty"`
	Field     *fieldFlow  `json:"field,omitempty"`
}

type documentKey struct{ path, revision string }

func (s *session) source(key documentKey) (string, error) {
	p, local := s.plan.project(key.path)
	if key.revision != "" {
		if text, ok := s.old.overlay[p.route(local)][local]; ok {
			return text, nil
		}
	}
	data, err := readSource(p.root, local)
	return string(data), err
}

func excerpt(text string, line int) string {
	for i := 1; i < line; i++ {
		_, rest, ok := strings.Cut(text, "\n")
		if !ok {
			return ""
		}
		text = rest
	}
	text, _, _ = strings.Cut(text, "\n")
	text = strings.TrimSpace(text)
	if len(text) > 300 {
		n := 300
		for !utf8.RuneStart(text[n]) {
			n--
		}
		text = text[:n] + "…"
	}
	return text
}

func (s *session) enrich(b *brief) {
	groups := make(map[documentKey][]*finding)
	var order []documentKey
	for _, list := range [][]finding{b.Sources, b.Local, b.Items} {
		for i := range list {
			f := &list[i]
			if f.Line == 0 {
				continue
			}
			key := documentKey{f.Path, f.Revision}
			if groups[key] == nil {
				order = append(order, key)
			}
			groups[key] = append(groups[key], f)
		}
	}
	warn := func(path string, err error) {
		msg := fmt.Sprintf("%s: evidence: %v", path, err)
		if !slices.Contains(b.Warnings, msg) {
			b.Warnings = append(b.Warnings, msg)
		}
	}
	for _, key := range order {
		text, err := s.source(key)
		if err != nil {
			warn(key.path, err)
			continue
		}
		items := groups[key]
		sites := make([]object, len(items))
		for i, f := range items {
			f.Code = excerpt(text, f.Line)
			sites[i] = object{"line": f.Line, "column": f.Column, "source": f.Role == "source"}
		}
		if !hasParser(key.path) {
			continue
		}
		var details []struct {
			evidence
			ConstructorAt *position
		}
		if err := s.inspect("evidence", object{"path": key.path, "text": text, "sites": sites}, &details); err != nil {
			warn(key.path, err)
			continue
		}
		for i, d := range details {
			f := items[i]
			f.evidence = d.evidence
			if d.ConstructorAt == nil || f.Argument == nil {
				continue
			}
			depth, limited := b.Depth.(int)
			if limited && f.Level >= depth {
				continue
			}
			f.Field, err = s.constructorField(f, *d.ConstructorAt, !limited || f.Level+1 < depth)
			if err != nil {
				warn(f.Path, err)
			}
		}
	}
}

// Follow one explicit constructor argument to `this.field = parameter`, then
// ask the existing TS index about that field, never about a text match. These
// are additional reading locations, not new scored edges or proof of a fault.
func (s *session) constructorField(f *finding, at position, follow bool) (*fieldFlow, error) {
	g := s.live
	if f.Revision != "" {
		g = s.old
	}
	p, local := s.plan.project(f.Path)
	a := p.route(local)
	if !a.constructorFlow {
		return nil, nil
	}
	var idx *lspIndex
	switch cached := g.indexes[a].(type) {
	case *cachedLSP:
		var err error
		idx, err = cached.server()
		if err != nil {
			return nil, err
		}
		if err = idx.ensureOpen(local); err != nil {
			return nil, err
		}
	case *lspIndex:
		idx = cached
	default:
		return nil, nil
	}
	var defs []reference
	err := idx.lsp.Call("textDocument/definition", object{"textDocument": object{"uri": idx.uri(local)}, "position": at}, &defs)
	if err != nil || len(defs) == 0 {
		return nil, err
	}
	path, ok := idx.localPath(defs[0].URI)
	if !ok {
		return nil, nil
	}
	key := documentKey{p.prefix + path, f.Revision}
	text, err := s.source(key)
	if err != nil {
		return nil, err
	}
	// TSC returns both the class and its constructor for `new`. Accept
	// multiple definitions only when every one leads to the same field.
	sites := make([]object, len(defs))
	for i, def := range defs {
		if def.URI != defs[0].URI {
			return nil, nil
		}
		pos := def.Range.Start
		sites[i] = object{"line": pos.Line + 1, "column": pos.Character + 1, "slot": f.Argument.Position}
	}
	var out []struct {
		Field *struct {
			fragment
			Name string
			At   position
		}
	}
	if err := s.inspect("evidence", object{"path": key.path, "text": text, "sites": sites}, &out); err != nil {
		return nil, err
	}
	if len(out) != len(defs) || out[0].Field == nil {
		return nil, nil
	}
	found := out[0].Field
	for _, def := range out[1:] {
		if def.Field == nil || def.Field.At != found.At {
			return nil, nil
		}
	}
	field := &fieldFlow{fragment: found.fragment, Path: key.path, Name: found.Name}
	if !follow {
		return field, nil
	}
	if err := idx.ensureOpen(path); err != nil {
		return field, err
	}
	refs, err := idx.referencesAt(path, span{Start: found.At, End: position{Line: found.At.Line, Character: found.At.Character + 1}}, found.Name)
	if err != nil {
		return field, err
	}
	for _, ref := range refs {
		if ref.path == path {
			continue
		}
		pos := ref.Range.Start
		field.References = append(field.References, impact.Step{Path: p.prefix + ref.path, Line: pos.Line + 1, Column: pos.Character + 1})
		if len(field.References) == 5 {
			break
		}
	}
	return field, nil
}
