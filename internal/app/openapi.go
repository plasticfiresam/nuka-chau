package app

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/plasticfiresam/nuka-chau/internal/index"
)

// Only explicitly registered contracts are indexed. Other JSON and YAML files
// in the project (including build and deployment settings) are not sources.
func addOpenAPI(l *layout, raw json.RawMessage) error {
	var c struct{ Type, Spec, OperationID, From, To string }
	if err := decodeConfig(raw, &c); err != nil {
		return err
	}
	p, path := l.project(c.Spec)
	ext := filepath.Ext(path)
	if p == nil || (ext != ".json" && ext != ".yaml" && ext != ".yml") || c.OperationID == "" {
		return fmt.Errorf("openapi requires a project-qualified JSON/YAML spec and operationId")
	}
	if p.byFile[path] == nil {
		if p.route(path) != nil {
			return fmt.Errorf("source already owned: %s", c.Spec)
		}
		a := &adapter{Name: "OpenAPI", open: openContract}
		p.byFile[path] = a
		p.adapters = append(p.adapters, a)
	}
	op := endpoint{c.Spec, c.OperationID}
	via := "OpenAPI · " + c.OperationID
	if c.From != "" {
		from, err := l.endpoint(c.From)
		if err != nil {
			return err
		}
		l.connect(from, op, "openapi", via)
	}
	to, err := l.endpoint(c.To)
	if err != nil {
		return err
	}
	l.connect(op, to, "openapi", via)
	return nil
}

type contractIndex struct {
	bucket  *index.Bucket
	root    string
	overlay map[string]string
	doc     []symbol
	refs    map[string][]reference
}

func openContract(_ context.Context, root string, _ *adapter, overlay map[string]string) (sourceIndex, error) {
	return &contractIndex{root: root, overlay: overlay}, nil
}

func (c *contractIndex) close() {
	c.doc, c.refs = nil, nil
}

func (c *contractIndex) pin(path, text string) error {
	c.close()
	c.overlay = map[string]string{path: text}
	return nil
}

func (c *contractIndex) refresh(_ map[string]bool) error {
	c.close()
	return nil
}

func (c *contractIndex) references(s *symbol) (uses, error) {
	return uses{locations: c.refs[s.Name], via: "OpenAPI $ref", kind: "schema"}, nil
}

func field(n *yaml.Node, name string) *yaml.Node {
	if n != nil && n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == name {
				return n.Content[i+1]
			}
		}
	}
	return nil
}

func yamlPos(n *yaml.Node) position {
	return position{Line: n.Line - 1, Character: n.Column - 1}
}

// Collect references and the last token of each declaration in the same pass.
// Never dereference external URLs, files or YAML aliases.
func (c *contractIndex) scan(path string, n *yaml.Node) position {
	end := yamlPos(n)
	end.Line += strings.Count(n.Value, "\n")
	end.Character += max(1, len(n.Value))
	for i, child := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && child.Value == "$ref" {
			ref := n.Content[i+1]
			if schema, ok := strings.CutPrefix(ref.Value, "#/components/schemas/"); ok {
				name := "schemas." + schema
				c.refs[name] = append(c.refs[name], reference{path: path, Range: span{Start: yamlPos(ref)}})
			}
		}
		if p := c.scan(path, child); end.compare(p) < 0 {
			end = p
		}
	}
	return end
}

func (c *contractIndex) symbols(path string) ([]symbol, error) {
	if c.doc != nil {
		return c.doc, nil
	}
	if c.bucket != nil {
		var saved struct {
			Doc  []lspCacheSymbol
			Refs map[string][]reference
		}
		if ok, err := c.bucket.Get("contracts", path, &saved); err != nil {
			return nil, err
		} else if ok {
			c.doc, c.refs = decodeLSPSymbols(saved.Doc), saved.Refs
			for _, list := range c.refs {
				for i := range list {
					list[i].path = path
				}
			}
			return c.doc, nil
		}
	}
	var data []byte
	if text, ok := c.overlay[path]; ok {
		data = []byte(text)
	} else {
		var err error
		data, err = readSource(c.root, path)
		if err != nil {
			return nil, err
		}
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(root.Content) == 0 {
		return nil, nil
	}
	doc := root.Content[0]
	c.refs = make(map[string][]reference)
	symbols := []symbol{}
	seen := make(map[string]bool)
	add := func(name string, key, selection, body *yaml.Node) error {
		if seen[name] {
			return fmt.Errorf("%s: duplicate OpenAPI declaration %s", path, name)
		}
		seen[name] = true
		start := yamlPos(selection)
		end := start
		end.Character += len(selection.Value)
		symbols = append(symbols, symbol{Name: name, path: path, Range: span{yamlPos(key), c.scan(path, body)}, SelectionRange: span{start, end}})
		return nil
	}
	if paths := field(doc, "paths"); paths != nil && paths.Kind == yaml.MappingNode {
		for i := 1; i < len(paths.Content); i += 2 {
			item := paths.Content[i]
			if item.Kind != yaml.MappingNode {
				continue
			}
			for j := 0; j < len(item.Content); j += 2 {
				key, body := item.Content[j], item.Content[j+1]
				switch key.Value {
				case "get", "post", "put", "patch", "delete", "head", "options", "trace":
					if id := field(body, "operationId"); id != nil && id.Value != "" {
						if err := add(id.Value, key, id, body); err != nil {
							return nil, err
						}
					}
				}
			}
		}
	}
	if schemas := field(field(doc, "components"), "schemas"); schemas != nil && schemas.Kind == yaml.MappingNode {
		for i := 0; i < len(schemas.Content); i += 2 {
			key := schemas.Content[i]
			if err := add("schemas."+key.Value, key, key, schemas.Content[i+1]); err != nil {
				return nil, err
			}
		}
	}
	if c.bucket != nil {
		if err := c.bucket.Put("contracts", path, object{"doc": encodeLSPSymbols(symbols), "refs": c.refs}); err != nil {
			return nil, err
		}
	}
	c.doc = symbols
	return symbols, nil
}
