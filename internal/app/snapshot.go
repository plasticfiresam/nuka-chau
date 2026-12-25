package app

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/plasticfiresam/nuka-chau/internal/index"
)

type snapshotFile struct {
	Hash string `json:"hash"`
	OID  string `json:"oid,omitempty"`
}

type sourceSnapshot struct {
	Files map[string]snapshotFile `json:"files"`
}

// The caller owns the bucket transaction, including rollback on any error.
// Only sources without an existing, byte-identical Git blob need private text.
func saveSnapshot(ctx context.Context, db *index.Bucket, p *projectRoot, hashes map[string]string) error {
	snapshot := sourceSnapshot{Files: make(map[string]snapshotFile, len(hashes))}
	var paths []string
	for path := range hashes {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	format := ""
	if len(paths) != 0 {
		data, err := snapshotGit(ctx, p.root, nil, "rev-parse", "--show-object-format")
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 128 || !bytes.Contains(exit.Stderr, []byte("not a git repository")) {
				return err
			}
		} else {
			format = strings.TrimSpace(string(data))
			if format != "sha1" && format != "sha256" {
				return fmt.Errorf("unsupported Git object format %q", format)
			}
		}
	}
	for _, path := range paths {
		file := snapshotFile{Hash: hashes[path]}
		if format != "" {
			data, err := snapshotSource(ctx, p, path, hashes[path])
			if err != nil {
				return err
			}
			var digest hash.Hash
			if format == "sha256" {
				digest = sha256.New()
			} else {
				digest = sha1.New()
			}
			fmt.Fprintf(digest, "blob %d\x00", len(data))
			digest.Write(data)
			file.OID = fmt.Sprintf("%x", digest.Sum(nil))
		}
		snapshot.Files[path] = file
	}
	exists, err := snapshotObjects(ctx, p, snapshot.Files)
	if err != nil {
		return err
	}
	if err := db.Clear("snapshot"); err != nil {
		return err
	}
	for _, path := range paths {
		file := snapshot.Files[path]
		if file.OID != "" && exists[file.OID] {
			continue
		}
		file.OID = ""
		snapshot.Files[path] = file
		data, err := snapshotSource(ctx, p, path, file.Hash)
		if err != nil {
			return err
		}
		// []byte preserves source bytes that are not valid UTF-8 through JSON.
		if err := db.Put("snapshot", "source:"+path, data); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return db.Put("snapshot", "manifest", snapshot)
}

func snapshotDiff(ctx context.Context, db *index.Bucket, p *projectRoot, hashes map[string]string) (*changes, error) {
	var snapshot sourceSnapshot
	found, err := db.Get("snapshot", "manifest", &snapshot)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("no saved snapshot for %s; run plan first", p.root)
	}
	if snapshot.Files == nil {
		return nil, fmt.Errorf("invalid snapshot for %s", p.root)
	}
	// Verify references without loading unchanged source texts. A lost object
	// must not silently turn a saved baseline into the current working tree.
	exists, err := snapshotObjects(ctx, p, snapshot.Files)
	if err != nil {
		return nil, err
	}
	for path, file := range snapshot.Files {
		if file.OID != "" && !exists[file.OID] {
			return nil, fmt.Errorf("snapshot Git blob %s for %s is missing", file.OID, path)
		}
	}
	c := &changes{tree: "snapshot", blobs: make(map[string]string), pinned: make(map[string]string)}
	for path, file := range snapshot.Files {
		if current, ok := hashes[path]; !ok || current != file.Hash {
			c.paths = append(c.paths, path)
			c.blobs[path] = file.Hash
		}
	}
	for path := range hashes {
		if _, ok := snapshot.Files[path]; !ok {
			c.paths = append(c.paths, path)
			c.blobs[path] = ""
			c.pinned[path] = ""
		}
	}
	slices.Sort(c.paths)
	if err := snapshotPin(ctx, db, p, snapshot.Files, c); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(c.paths) == 0 {
		return c, nil
	}
	// A configured TMPDIR inside the source tree is not a private scratch area.
	tmpRoot, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return nil, err
	}
	projectRoot, err := filepath.EvalSymlinks(p.root)
	if err != nil {
		return nil, err
	}
	if within(projectRoot, tmpRoot) {
		return nil, fmt.Errorf("snapshot diff temporary directory is inside project %s", p.root)
	}
	tmp, err := os.MkdirTemp(tmpRoot, "nuka-snapshot-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	previous, current := filepath.Join(tmp, "previous"), filepath.Join(tmp, "current")
	for _, path := range c.paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var data []byte
		if digest, ok := hashes[path]; ok {
			data, err = snapshotSource(ctx, p, path, digest)
			if err != nil {
				return nil, err
			}
		}
		if err := os.WriteFile(previous, []byte(c.pinned[path]), 0600); err != nil {
			return nil, err
		}
		if err := os.WriteFile(current, data, 0600); err != nil {
			return nil, err
		}
		patch, err := snapshotGit(ctx, p.root, nil, "diff", "--no-index", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "-U0", "--inter-hunk-context=0", "--", previous, current)
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				return nil, err
			}
		}
		for _, m := range hunk.FindAllSubmatch(patch, -1) {
			c.previous = addRange(c.previous, path, m[1], m[2])
			c.current = addRange(c.current, path, m[3], m[4])
		}
	}
	return c, nil
}

func snapshotSource(ctx context.Context, p *projectRoot, path, digest string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := readSource(p.root, path)
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return nil, fmt.Errorf("source changed while reading snapshot: %s", path)
	}
	return data, nil
}

func snapshotObjects(ctx context.Context, p *projectRoot, files map[string]snapshotFile) (map[string]bool, error) {
	ids := make(map[string]bool)
	for _, file := range files {
		if file.OID != "" {
			ids[file.OID] = false
		}
	}
	if len(ids) == 0 {
		return ids, ctx.Err()
	}
	var input bytes.Buffer
	for id := range ids {
		fmt.Fprintln(&input, id)
	}
	data, err := snapshotGit(ctx, p.root, input.Bytes(), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	for range ids {
		line, rest, ok := bytes.Cut(data, []byte{'\n'})
		if !ok {
			return nil, fmt.Errorf("incomplete snapshot Git object check")
		}
		fields := bytes.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("invalid snapshot Git object check: %s", line)
		}
		object := string(fields[0])
		if _, ok := ids[object]; !ok {
			return nil, fmt.Errorf("unexpected snapshot Git object %s", object)
		}
		switch string(fields[1]) {
		case "blob":
			ids[object] = true
		case "missing":
		default:
			return nil, fmt.Errorf("snapshot Git object %s is not a blob", object)
		}
		data = rest
	}
	if len(data) != 0 {
		return nil, fmt.Errorf("unexpected snapshot Git object check data")
	}
	return ids, nil
}

func snapshotPin(ctx context.Context, db *index.Bucket, p *projectRoot, files map[string]snapshotFile, c *changes) error {
	var input bytes.Buffer
	var gitPaths []string
	for _, path := range c.paths {
		file, ok := files[path]
		if !ok {
			continue
		}
		if file.OID != "" {
			fmt.Fprintln(&input, file.OID)
			gitPaths = append(gitPaths, path)
			continue
		}
		var data []byte
		found, err := db.Get("snapshot", "source:"+path, &data)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("snapshot source is missing: %s", path)
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != file.Hash {
			return fmt.Errorf("snapshot source has changed: %s", path)
		}
		c.pinned[path] = string(data)
	}
	if len(gitPaths) == 0 {
		return ctx.Err()
	}
	data, err := snapshotGit(ctx, p.root, input.Bytes(), "cat-file", "--batch")
	if err != nil {
		return err
	}
	for _, path := range gitPaths {
		header, rest, ok := bytes.Cut(data, []byte{'\n'})
		file := files[path]
		size, err := strconv.Atoi(strings.TrimPrefix(string(header), file.OID+" blob "))
		if !ok || err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return fmt.Errorf("invalid or missing snapshot Git blob for %s", path)
		}
		if fmt.Sprintf("%x", sha256.Sum256(rest[:size])) != file.Hash {
			return fmt.Errorf("snapshot Git blob has changed: %s", path)
		}
		c.pinned[path] = string(rest[:size])
		data = rest[size+1:]
	}
	if len(data) != 0 {
		return fmt.Errorf("unexpected snapshot Git blob data")
	}
	return nil
}

func snapshotGit(ctx context.Context, root string, input []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks"}, args...)...)
	cmd.Dir = root
	// Reading a missing promisor object must not fetch or write into .git.
	// Replacement refs must not substitute different bytes for a confirmed OID.
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1")
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return out, fmt.Errorf("git %s: %s: %w", args[0], strings.TrimSpace(string(exit.Stderr)), err)
		}
		return out, err
	}
	return out, nil
}
