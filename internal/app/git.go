package app

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func git(ctx context.Context, root string, stdin *bytes.Buffer, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks"}, args...)...)
	cmd.Dir = root
	if stdin != nil {
		cmd.Stdin = stdin
	}
	out, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		return nil, fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(exit.Stderr)))
	}
	return out, err
}

type changes struct {
	current, previous []target
	paths             []string
	blobs             map[string]string
	pinned            map[string]string
	tree              string
}

var hunk = regexp.MustCompile(`(?m)^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

func addRange(dst []target, path string, start, count []byte) []target {
	first, _ := strconv.Atoi(string(start))
	n := 1
	if count != nil {
		n, _ = strconv.Atoi(string(count))
	}
	if n == 0 {
		return dst
	}
	return append(dst, target{path: path, first: first, last: first + n - 1})
}

func (p *projectRoot) diff(ctx context.Context, base string) (*changes, error) {
	tree, err := git(ctx, p.root, nil, "rev-parse", "--verify", "--end-of-options", base+"^{tree}")
	if err != nil {
		return nil, err
	}
	c := &changes{tree: strings.TrimSpace(string(tree)), blobs: make(map[string]string)}
	var specs []string
	for ext := range p.byExt {
		specs = append(specs, "*"+ext)
	}
	for path := range p.byFile {
		specs = append(specs, ":(literal)"+path)
	}
	args := []string{"diff", "--patch-with-raw", "--no-abbrev", "-z", "--no-color", "--relative", "--no-renames", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "-U0", "--inter-hunk-context=0", c.tree, "--"}
	data, err := git(ctx, p.root, nil, append(args, specs...)...)
	if err != nil {
		return nil, err
	}
	// --raw -z gives exact filenames and old blob IDs in patch order. Never
	// split a quoted diff header on spaces or guess a line adjacent to a deletion.
	if len(data) != 0 {
		raw, patch, ok := bytes.Cut(data, []byte{0, 0})
		if !ok {
			return nil, fmt.Errorf("missing Git patch separator")
		}
		parts := bytes.Split(raw, []byte{0})
		patches := bytes.Split(patch, []byte("\ndiff --git "))
		if len(parts) != 2*len(patches) {
			return nil, fmt.Errorf("Git patch and file lists differ")
		}
		for i, body := range patches {
			info := bytes.Fields(parts[i*2])
			path := string(parts[i*2+1])
			if len(info) != 5 || string(info[4]) == "U" {
				return nil, fmt.Errorf("unresolved Git entry: %s", path)
			}
			if p.route(path) == nil || bytes.Contains(info[0], []byte("120000")) || string(info[1]) == "120000" {
				continue
			}
			c.paths = append(c.paths, path)
			if string(info[4]) == "A" {
				c.blobs[path] = ""
			} else {
				c.blobs[path] = string(info[2])
			}
			for _, m := range hunk.FindAllSubmatch(body, -1) {
				c.previous = addRange(c.previous, path, m[1], m[2])
				c.current = addRange(c.current, path, m[3], m[4])
			}
		}
	}
	others, err := git(ctx, p.root, nil, append([]string{"ls-files", "--others", "--exclude-standard", "-z", "--"}, specs...)...)
	if err != nil {
		return nil, err
	}
	for _, name := range bytes.Split(others, []byte{0}) {
		path := string(name)
		if p.route(path) == nil {
			continue
		}
		if _, ok := c.blobs[path]; !ok {
			c.paths = append(c.paths, path)
			c.blobs[path] = ""
		}
		c.current = append(c.current, target{path: path})
	}
	slices.Sort(c.paths)
	return c, nil
}

// Overlay only touched sources, in one batch. Unchanged files, compiler
// configuration and dependencies stay on disk; the working tree is never edited.
func (c *changes) overlay(ctx context.Context, root string) (map[string]string, error) {
	if c.pinned != nil {
		return c.pinned, nil
	}
	var input bytes.Buffer
	for _, path := range c.paths {
		if id := c.blobs[path]; id != "" {
			fmt.Fprintln(&input, id)
		}
	}
	data, err := git(ctx, root, &input, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	files := make(map[string]string, len(c.paths))
	for _, path := range c.paths {
		id := c.blobs[path]
		if id == "" {
			files[path] = ""
			continue
		}
		header, rest, _ := bytes.Cut(data, []byte{'\n'})
		size, err := strconv.Atoi(strings.TrimPrefix(string(header), id+" blob "))
		if err != nil || size < 0 || size >= len(rest) {
			return nil, fmt.Errorf("invalid Git blob for %s", path)
		}
		files[path] = string(rest[:size])
		data = rest[size+1:]
	}
	return files, nil
}
