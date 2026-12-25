// Package impact models the graph and scores its per-file effects.
package impact

import (
	"cmp"
	"slices"
	"strings"
)

// Step locates a source or a use in an impact explanation.
type Step struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Column int    `json:"column,omitempty"`
	Symbol string `json:"symbol,omitempty"`
	Via    string `json:"via,omitempty"`
}

// File summarizes a file's impact and its shortest explanation.
type File struct {
	Path         string         `json:"path"`
	Level        int            `json:"level"`
	Sources      []Step         `json:"sources,omitempty"`
	Chain        []Step         `json:"chain,omitempty"`
	Revision     string         `json:"revision,omitempty"`
	Score        int            `json:"score,omitempty"`
	Contributors []Contribution `json:"contributors,omitempty"`
}

// Result indexes file impact summaries by source path.
type Result map[string]*File

// Source marks path as changed, replacing any nonzero-level summary.
// The result map must be initialized before calling Source.
func (r Result) Source(path string) *File {
	if r[path] == nil || r[path].Level != 0 {
		r[path] = &File{Path: path}
	}
	return r[path]
}

// Sorted returns file summaries ordered by level and then path.
func (r Result) Sorted() []File {
	files := make([]File, 0, len(r))
	for _, f := range r {
		files = append(files, *f)
	}
	slices.SortFunc(files, func(a, b File) int {
		if a.Level != b.Level {
			return cmp.Compare(a.Level, b.Level)
		}
		return strings.Compare(a.Path, b.Path)
	})
	return files
}
