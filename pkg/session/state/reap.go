package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Reap removes the state file, lock and inbox of every session whose agent
// process is gone and whose state has not changed for retention, and returns
// their ids. The session DB keeps their history; these files only cached what
// the live process knew.
func (s Store) Reap(retention time.Duration) ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing session state: %w", err)
	}
	cutoff := time.Now().Add(-retention)
	var reaped []string
	for _, entry := range entries {
		if err := s.reapOrphanLock(entry, cutoff); err != nil {
			return reaped, err
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || entry.IsDir() || validName("session id", id) != nil {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		done, err := s.reapIfDead(id)
		if err != nil {
			return reaped, err
		}
		if done {
			reaped = append(reaped, id)
		}
	}
	sort.Strings(reaped)
	return reaped, nil
}

// reapOrphanLock removes a {id}.lock that has no state file beside it and was
// last touched before cutoff.
func (s Store) reapOrphanLock(entry os.DirEntry, cutoff time.Time) error {
	id, ok := strings.CutSuffix(entry.Name(), ".lock")
	if !ok || entry.IsDir() {
		return nil
	}
	if _, err := os.Stat(filepath.Join(s.Dir, id+".json")); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	info, err := entry.Info()
	if errors.Is(err, os.ErrNotExist) || (err == nil && info.ModTime().After(cutoff)) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.Dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing orphan lock %s: %w", entry.Name(), err)
	}
	return nil
}

func (s Store) reapIfDead(id string) (bool, error) {
	unlock, err := s.lock(id)
	if err != nil {
		return false, err
	}
	defer unlock()
	current, err := s.Load(id)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if current.Process != nil && Live(*current.Process) {
		return false, nil
	}
	for _, path := range []string{filepath.Join(s.Dir, id+".inbox"), filepath.Join(s.Dir, id+".json")} {
		if err := os.RemoveAll(path); err != nil {
			return false, fmt.Errorf("removing %s: %w", path, err)
		}
	}
	// The lock goes last, after the files it guards, while it is still held.
	if err := os.Remove(filepath.Join(s.Dir, id+".lock")); err != nil {
		return false, fmt.Errorf("removing %s lock: %w", id, err)
	}
	return true, nil
}
