package executor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	f "github.com/pypto-tools/pto-center/internal/localfiles"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

// A power failure between switching the program and recording the outcome
// must leave both images available for recovery.
type releasePin struct {
	Hash, Previous, Candidate string
}

func recordReleasePin(dir string, task p.Task, old string) error {
	if !p.Digest.MatchString(task.ID) || !p.Digest.MatchString(task.Bundle) {
		return errors.New("invalid deployment identity")
	}
	pins := filepath.Join(dir, "recovery")
	if err := trustedDirectory(pins, 0700); err != nil {
		return err
	}
	pin := releasePin{Hash: task.Fingerprint(), Previous: strings.TrimPrefix(old, "releases/"), Candidate: task.Bundle}
	data, err := json.Marshal(pin)
	if err != nil {
		return err
	}
	return f.Create(filepath.Join(pins, task.ID), data, 0600)
}

func pruneReleases(dir, journal string) error {
	pins := filepath.Join(dir, "recovery")
	entries, err := os.ReadDir(pins)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	current, err := activeRelease(dir)
	if err != nil {
		return err
	}
	keep := map[string]bool{strings.TrimPrefix(current, "releases/"): true}
	previous, err := f.ReadLimit(filepath.Join(dir, "previous"), 64)
	if err == nil {
		if !p.Digest.Match(previous) {
			return errors.New("invalid previous release")
		}
		keep[string(previous)] = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		if !p.Digest.MatchString(e.Name()) {
			continue
		}
		path := filepath.Join(pins, e.Name())
		raw, err := f.ReadLimit(path, 1024)
		var pin releasePin
		if err != nil || json.Unmarshal(raw, &pin) != nil || !p.Digest.MatchString(pin.Hash) ||
			!p.Digest.MatchString(pin.Candidate) || (pin.Previous != "" && !p.Digest.MatchString(pin.Previous)) {
			return fmt.Errorf("invalid release recovery record %s", e.Name())
		}
		raw, err = f.ReadLimit(filepath.Join(journal, e.Name()+".json"), 8192)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		var completed receipt
		if err == nil && json.Unmarshal(raw, &completed) == nil && completed.Hash == pin.Hash &&
			p.Final(completed.Result.Status) && completed.Result.Status != "unknown" {
			if err := os.Remove(path); err != nil {
				return err
			}
		} else {
			keep[pin.Previous], keep[pin.Candidate] = true, true
		}
	}
	if err := f.SyncDir(pins); err != nil {
		return err
	}
	releases := filepath.Join(dir, "releases")
	if err := trustedDirectory(releases, 0755); err != nil {
		return err
	}
	entries, err = os.ReadDir(releases)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && p.Digest.MatchString(e.Name()) && !keep[e.Name()] {
			if err := os.RemoveAll(filepath.Join(releases, e.Name())); err != nil {
				return err
			}
		}
	}
	return f.SyncDir(releases)
}
