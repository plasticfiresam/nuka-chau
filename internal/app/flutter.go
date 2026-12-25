package app

import "strings"

// Only bridge methods that resolve to the framework, not unrelated methods
// named build. A State's users lead back to its widget through createState.
func flutterReceiver(w *lspIndex, s *symbol) (*symbol, error) {
	if s.Kind != 6 || !w.lsp.HasExtension("super") {
		return nil, nil
	}
	class, method, _ := strings.Cut(s.Name, ".")
	switch method {
	case "build", "createState", "initState", "didUpdateWidget", "didChangeDependencies", "activate", "deactivate", "dispose", "reassemble":
	default:
		return nil, nil
	}
	var parent struct{ URI string }
	if err := w.lsp.Call("dart/textDocument/super", object{
		"textDocument": object{"uri": w.uri(s.path)}, "position": s.SelectionRange.Start,
	}, &parent); err != nil {
		return nil, err
	}
	if !strings.HasSuffix(parent.URI, "/flutter/lib/src/widgets/framework.dart") && parent.URI != "package:flutter/src/widgets/framework.dart" {
		return nil, nil
	}
	doc := w.docs[s.path]
	for i := range doc {
		if doc[i].Name == class && doc[i].Range.contains(s.SelectionRange.Start) {
			return &doc[i], nil
		}
	}
	return nil, nil
}
