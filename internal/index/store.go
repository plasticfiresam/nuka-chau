// Package index stores compressed analysis facts in a transactional index.
package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/golang/snappy"
	_ "github.com/mattn/go-sqlite3"
)

// Store publishes facts in one transaction, leaving the last index intact on rollback.
type Store struct {
	db          *sql.DB
	tx          *sql.Tx
	read, write *sql.Stmt
	wrote       bool
}

// Open opens a private index file and begins its write transaction.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "_journal_mode=WAL&_synchronous=FULL&_txlock=immediate&_busy_timeout=10000"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err = s.begin(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) begin(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	s.tx = tx
	_, err = tx.Exec(`CREATE TABLE IF NOT EXISTS facts (
		scope TEXT NOT NULL, space TEXT NOT NULL, key TEXT NOT NULL, value BLOB NOT NULL,
		PRIMARY KEY(scope,space,key)) WITHOUT ROWID`)
	if err != nil {
		return err
	}
	s.read, err = tx.Prepare(`SELECT value FROM facts WHERE scope=? AND space=? AND key=?`)
	if err != nil {
		return err
	}
	s.write, err = tx.Prepare(`INSERT INTO facts VALUES (?,?,?,?) ON CONFLICT(scope,space,key) DO UPDATE SET value=excluded.value`)
	return err
}

// Bucket returns the facts belonging to scope.
func (s *Store) Bucket(scope string) *Bucket {
	return &Bucket{store: s, scope: scope}
}

// Close rolls back any uncommitted changes and closes the index.
func (s *Store) Close() {
	if s.tx != nil {
		s.tx.Rollback()
	}
	s.db.Close()
}

// Commit publishes the transaction.
func (s *Store) Commit() error {
	return s.tx.Commit()
}

// Dirty reports whether Put has attempted to write a persistent value.
func (s *Store) Dirty() bool {
	return s.wrote
}

// Rebuild removes analysis facts while preserving saved plans.
func (s *Store) Rebuild() error {
	_, err := s.tx.Exec(`DELETE FROM facts WHERE scope NOT LIKE 'plan:%'`)
	return err
}

type factKey struct{ space, key string }

// Bucket groups facts by scope and optionally keeps private copy-on-write changes.
type Bucket struct {
	store     *Store
	scope     string
	overrides map[factKey][]byte
	cleared   map[string]bool
	reset     bool
}

// Reset removes all facts in this scope, or masks them in an overlay.
func (b *Bucket) Reset() error {
	if b.overrides != nil {
		clear(b.overrides)
		clear(b.cleared)
		b.reset = true
		return nil
	}
	_, err := b.store.tx.Exec(`DELETE FROM facts WHERE scope=?`, b.scope)
	return err
}

// Overlay returns a private copy-on-write view of this scope's stored facts.
func (b *Bucket) Overlay() *Bucket {
	return &Bucket{store: b.store, scope: b.scope, overrides: make(map[factKey][]byte), cleared: make(map[string]bool)}
}

// Get decodes a fact into dst and reports whether it exists.
func (b *Bucket) Get(space, key string, dst any) (bool, error) {
	data, ok := b.overrides[factKey{space, key}]
	if !ok && !b.reset && !b.cleared[space] {
		err := b.store.read.QueryRow(b.scope, space, key).Scan(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	if data == nil {
		return false, nil
	}
	raw, err := snappy.Decode(nil, data)
	if err == nil {
		err = json.Unmarshal(raw, dst)
	}
	if err != nil {
		return false, fmt.Errorf("invalid index entry %s/%s (run index -rebuild): %w", space, key, err)
	}
	return true, nil
}

// Put stores a fact as compressed JSON.
func (b *Bucket) Put(space, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data := snappy.Encode(nil, raw)
	if b.overrides != nil {
		b.overrides[factKey{space, key}] = data
		return nil
	}
	b.store.wrote = true
	_, err = b.store.write.Exec(b.scope, space, key, data)
	return err
}

// Drop removes a fact.
func (b *Bucket) Drop(space, key string) error {
	if b.overrides != nil {
		b.overrides[factKey{space, key}] = nil
		return nil
	}
	_, err := b.store.tx.Exec(`DELETE FROM facts WHERE scope=? AND space=? AND key=?`, b.scope, space, key)
	return err
}

// Clear removes all facts in a space within this scope.
func (b *Bucket) Clear(space string) error {
	if b.overrides != nil {
		for k := range b.overrides {
			if k.space == space {
				delete(b.overrides, k)
			}
		}
		b.cleared[space] = true
		return nil
	}
	_, err := b.store.tx.Exec(`DELETE FROM facts WHERE scope=? AND space=?`, b.scope, space)
	return err
}
