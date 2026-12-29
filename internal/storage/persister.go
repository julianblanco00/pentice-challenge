// Package storage saves raw bytes per table name; it is the only code that touches the disk.
package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// Persister stores a table's serialized bytes. Save must be all-or-nothing.
type Persister interface {
	Load(ctx context.Context, table string) ([]byte, error)
	Save(ctx context.Context, table string, data []byte) error
}

// FilePersister stores each table as <dir>/<table>.json.
type FilePersister struct {
	dir string
}

func NewFilePersister(dir string) *FilePersister {
	return &FilePersister{dir: dir}
}

func (p *FilePersister) path(table string) string {
	return filepath.Join(p.dir, table+".json")
}

func (p *FilePersister) Load(ctx context.Context, table string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p.path(table))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// Save writes to a temp file and renames it, so a crash never leaves a half-written file.
func (p *FilePersister) Save(ctx context.Context, table string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(p.dir, 0o755); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	tmp, err := os.CreateTemp(p.dir, table+".json.tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmp.Name(), p.path(table)); err != nil {
		return fmt.Errorf("replace table file: %w", err)
	}
	return nil
}

// MemoryPersister is used in tests.
type MemoryPersister struct {
	mu   sync.Mutex
	data map[string][]byte
}

func NewMemoryPersister() *MemoryPersister {
	return &MemoryPersister{data: map[string][]byte{}}
}

func (p *MemoryPersister) Load(ctx context.Context, table string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.data[table], nil
}

func (p *MemoryPersister) Save(ctx context.Context, table string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.data[table] = bytes.Clone(data)
	return nil
}

// LoadJSON decodes a table into v. A table that was never saved leaves v untouched.
func LoadJSON(ctx context.Context, p Persister, table string, v any) error {
	data, err := p.Load(ctx, table)
	if err != nil || data == nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func SaveJSON(ctx context.Context, p Persister, table string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return p.Save(ctx, table, data)
}
