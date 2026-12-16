package shim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	DefaultPolicyPath = "/run/xui-factor/shim-policy.json"
	pendingUserPrefix = "xf_pend>>>"
	maxPolicyBytes    = 16 << 20
)

// IsPendingCounterKey reports whether a stat name is an internal shim counter key.
func IsPendingCounterKey(name string) bool {
	return strings.HasPrefix(name, pendingUserPrefix)
}

type PolicyStore struct {
	Path string
}

func NewPolicyStore(path string) *PolicyStore {
	if strings.TrimSpace(path) == "" {
		path = DefaultPolicyPath
	}
	return &PolicyStore{Path: path}
}

func (s *PolicyStore) Stat() (os.FileInfo, error) {
	return os.Stat(s.Path)
}

func (s *PolicyStore) Load() (PolicySnapshot, error) {
	info, err := os.Lstat(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PolicySnapshot{}, nil
		}
		return PolicySnapshot{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return PolicySnapshot{}, fmt.Errorf("refusing to read symlinked shim policy %q", s.Path)
	}
	if info.Size() > maxPolicyBytes {
		return PolicySnapshot{}, fmt.Errorf("shim policy %q exceeds %d bytes", s.Path, maxPolicyBytes)
	}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return PolicySnapshot{}, err
	}
	var snap PolicySnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return PolicySnapshot{}, fmt.Errorf("parse shim policy %q: %w", s.Path, err)
	}
	return snap, nil
}

// Write atomically replaces the policy snapshot via temp-file + fsync + rename.
func (s *PolicyStore) Write(snap PolicySnapshot) error {
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create shim policy dir: %w", err)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("marshal shim policy: %w", err)
	}
	if len(data) > maxPolicyBytes {
		return fmt.Errorf("shim policy exceeds %d bytes", maxPolicyBytes)
	}
	tmp, err := os.CreateTemp(dir, ".shim-policy-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp shim policy: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, s.Path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// Watch polls the policy file for generation changes (and a lightweight trigger
// channel) so the proxy hot-reloads rules without restarting Xray.
func WatchPolicy(ctx context.Context, store *PolicyStore, interval time.Duration, onUpdate func(PolicySnapshot)) {
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	var lastGen int64 = -1
	load := func() {
		snap, err := store.Load()
		if err != nil || snap.Generation == 0 {
			return
		}
		if snap.Generation != lastGen {
			lastGen = snap.Generation
			if onUpdate != nil {
				onUpdate(snap)
			}
		}
	}
	load()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			load()
		}
	}
}
