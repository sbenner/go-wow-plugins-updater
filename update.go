package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type installed struct {
	FileID  int      `json:"file_id"`
	Version string   `json:"version"`
	Folders []string `json:"folders"`
}

type lockFile struct {
	AddonsDir string            `json:"addons_dir"`
	Projects  map[int]installed `json:"projects"`
}

func loadLock(path, dir string) (lockFile, error) {
	state := lockFile{AddonsDir: dir, Projects: make(map[int]installed)}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	state = lockFile{}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, err
	}
	if state.AddonsDir != dir || state.Projects == nil {
		return state, errors.New("lock file does not match this AddOns directory or is invalid")
	}
	owners := make(map[string]int)
	for id, entry := range state.Projects {
		if id <= 0 || entry.FileID <= 0 || entry.Version == "" || len(entry.Folders) == 0 {
			return state, fmt.Errorf("invalid lock entry for project %d", id)
		}
		for _, name := range entry.Folders {
			key := strings.ToLower(name)
			if !validModule(name) || owners[key] != 0 {
				return state, fmt.Errorf("invalid or duplicate lock folder %q", name)
			}
			owners[key] = id
		}
	}
	return state, nil
}

func writeLock(path string, state lockFile) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".wow-lock-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(state); err != nil {
		f.Close()
		return err
	}
	err = errors.Join(f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func update(ctx context.Context, api curseForge, cfg config, lockPath string, dryRun bool, out io.Writer) error {
	dir, err := filepath.Abs(cfg.AddonsDir)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err == nil {
		dir = resolved
	} else if !dryRun || !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("resolve AddOns directory: %w", err)
	}
	if !dryRun {
		// Directory locks avoid creating coordination files and are released on exit.
		addonsDir, err := lockDirectory(dir)
		if err != nil {
			return err
		}
		defer addonsDir.Close()
		lockDir, err := filepath.Abs(filepath.Dir(lockPath))
		if err != nil {
			return err
		}
		lockDir, err = filepath.EvalSymlinks(lockDir)
		if err != nil {
			return err
		}
		if lockDir != dir {
			stateDir, err := lockDirectory(lockDir)
			if err != nil {
				return err
			}
			defer stateDir.Close()
		}
	}
	state, err := loadLock(lockPath, dir)
	if err != nil {
		return fmt.Errorf("read addons.lock.json: %w", err)
	}
	for _, a := range cfg.Addons {
		r, err := api.latest(ctx, a.ID)
		if err != nil {
			return fmt.Errorf("%s: %w", a.Name, err)
		}
		current := state.Projects[a.ID]
		if current.FileID == r.ID && foldersPresent(dir, current.Folders) {
			fmt.Fprintf(out, "%s is up to date (%s, file %d)\n", a.Name, current.Version, r.ID)
			continue
		}
		version := r.DisplayName
		if version == "" {
			version = r.FileName
		}
		if dryRun {
			fmt.Fprintf(out, "Would install %s %s (file %d)\n", a.Name, version, r.ID)
			continue
		}
		if err := install(ctx, api, r, version, state, lockPath); err != nil {
			return fmt.Errorf("%s: %w", a.Name, err)
		}
		fmt.Fprintf(out, "Installed %s %s (file %d)\n", a.Name, version, r.ID)
	}
	return nil
}

func lockDirectory(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.IsDir() {
		err = errors.New("expected a directory")
	}
	if err == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("lock directory %s: %w", path, err)
	}
	return f, nil
}

func foldersPresent(dir string, folders []string) bool {
	for _, name := range folders {
		if !hasTOC(filepath.Join(dir, name), name) {
			return false
		}
	}
	return true
}

func hasTOC(path, name string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && isModuleTOC(name, entry.Name()) {
			return true
		}
	}
	return false
}

func install(ctx context.Context, api curseForge, r release, version string, state lockFile, lockPath string) error {
	dir := state.AddonsDir
	stage, err := os.MkdirTemp(dir, ".wow-update-")
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			os.RemoveAll(stage)
		}
	}()
	archive := filepath.Join(stage, "download.zip")
	if err := api.download(ctx, r, archive); err != nil {
		return err
	}
	payload := filepath.Join(stage, "payload")
	folders, err := extractArchive(archive, payload)
	if err != nil {
		return err
	}
	backup := filepath.Join(stage, "backup")
	if err := os.Mkdir(backup, 0700); err != nil {
		return err
	}
	for _, name := range folders {
		for id, entry := range state.Projects {
			if id == r.ModID {
				continue
			}
			for _, owned := range entry.Folders {
				if strings.EqualFold(name, owned) {
					return fmt.Errorf("folder %q belongs to project %d", name, id)
				}
			}
		}
		target := filepath.Join(dir, name)
		if _, err := os.Lstat(target); err == nil {
			if !hasTOC(target, name) {
				return fmt.Errorf("refusing to replace %q without a matching addon TOC", target)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var moved, replaced []string
	rollback := func(cause error) error {
		var rollbackErr error
		for _, name := range moved {
			rollbackErr = errors.Join(rollbackErr, os.Rename(filepath.Join(dir, name), filepath.Join(payload, name)))
		}
		for _, name := range replaced {
			rollbackErr = errors.Join(rollbackErr, os.Rename(filepath.Join(backup, name), filepath.Join(dir, name)))
		}
		if rollbackErr != nil {
			cleanup = false
			return errors.Join(cause, fmt.Errorf("rollback failed; staging and backups retained at %s: %w", stage, rollbackErr))
		}
		return cause
	}
	for _, name := range folders {
		target := filepath.Join(dir, name)
		if err := os.Rename(target, filepath.Join(backup, name)); err == nil {
			replaced = append(replaced, name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return rollback(err)
		}
		if err := os.Rename(filepath.Join(payload, name), target); err != nil {
			return rollback(err)
		}
		moved = append(moved, name)
	}
	old, hadOld := state.Projects[r.ModID]
	state.Projects[r.ModID] = installed{FileID: r.ID, Version: version, Folders: folders}
	if err := writeLock(lockPath, state); err != nil {
		if hadOld {
			state.Projects[r.ModID] = old
		} else {
			delete(state.Projects, r.ModID)
		}
		return rollback(fmt.Errorf("write addons.lock.json: %w", err))
	}
	return nil
}
