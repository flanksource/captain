package objectstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// FileStore keeps each object as a file under a root directory.
type FileStore struct {
	root string
}

// NewFileStore stores objects under dir, which it creates on first write.
func NewFileStore(dir string) (*FileStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("transcript store directory is empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve transcript store directory %q: %w", dir, err)
	}
	return &FileStore{root: abs}, nil
}

func (s *FileStore) URL() string { return "file://" + s.root }

func (s *FileStore) path(key string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(key, "/")))
	if clean == "." || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("invalid object key %q", key)
	}
	return filepath.Join(s.root, clean), nil
}

// Put writes through a temporary sibling and a rename, so a reader never sees
// a partial object.
func (s *FileStore) Put(_ context.Context, key string, data []byte) error {
	target, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return fmt.Errorf("create object directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".tmp-*")
	if err != nil {
		return fmt.Errorf("create object %s: %w", key, err)
	}
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write object %s: %w", key, err)
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("commit object %s: %w", key, err)
	}
	return nil
}

func (s *FileStore) Get(_ context.Context, key string) ([]byte, error) {
	target, err := s.path(key)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(target)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	if err != nil {
		return nil, fmt.Errorf("read object %s: %w", key, err)
	}
	return data, nil
}

// DeletePrefix removes the directory a prefix ending in "/" names, or every
// file in its parent directory that starts with it.
func (s *FileStore) DeletePrefix(_ context.Context, prefix string) error {
	if strings.TrimSpace(strings.Trim(prefix, "/")) == "" {
		return fmt.Errorf("refusing to delete the whole transcript store")
	}
	target, err := s.path(prefix)
	if err != nil {
		return err
	}
	if strings.HasSuffix(prefix, "/") {
		if err := os.RemoveAll(target); err != nil {
			return fmt.Errorf("delete objects under %s: %w", prefix, err)
		}
		return nil
	}
	entries, err := os.ReadDir(filepath.Dir(target))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list objects under %s: %w", prefix, err)
	}
	base := filepath.Base(target)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), base) {
			if err := os.RemoveAll(filepath.Join(filepath.Dir(target), entry.Name())); err != nil {
				return fmt.Errorf("delete object %s: %w", entry.Name(), err)
			}
		}
	}
	return nil
}
