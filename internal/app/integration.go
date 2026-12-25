package app

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Integrations describe direction of impact, not direction of invocation.
// Edges are keyed by both the project-qualified file and full declaration name.
type endpoint struct{ path, name string }
type binding struct {
	to        endpoint
	kind, via string
}

type integration func(*layout, json.RawMessage) error

var integrations = map[string]integration{
	"link":    addLink,
	"openapi": addOpenAPI,
}

func (l *layout) integrate(raw json.RawMessage) error {
	var config struct{ Type string }
	if err := json.Unmarshal(raw, &config); err != nil {
		return err
	}
	install := integrations[config.Type]
	if install == nil {
		return fmt.Errorf("unknown integration %q", config.Type)
	}
	return install(l, raw)
}

func (l *layout) endpoint(input string) (endpoint, error) {
	path, name, _ := strings.Cut(input, "#")
	if name == "" || !l.accepts(path) {
		return endpoint{}, fmt.Errorf("expected project/file#Qualified.symbol, got %q", input)
	}
	return endpoint{path, name}, nil
}

func (l *layout) connect(from, to endpoint, kind, via string) {
	edge := binding{to, kind, via}
	for _, b := range l.links[from] {
		if b == edge {
			return
		}
	}
	l.links[from] = append(l.links[from], edge)
}

func addLink(l *layout, raw json.RawMessage) error {
	var link struct{ Type, From, To, Label string }
	if err := decodeConfig(raw, &link); err != nil {
		return err
	}
	from, err := l.endpoint(link.From)
	if err != nil {
		return err
	}
	to, err := l.endpoint(link.To)
	if err != nil {
		return err
	}
	if link.Label == "" {
		link.Label = "link"
	}
	l.connect(from, to, "link", link.Label)
	return nil
}
