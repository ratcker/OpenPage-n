package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

type savedAttempt struct {
	DeliveryID string               `json:"delivery_id"`
	Attempt    int64                `json:"attempt"`
	AttemptID  string               `json:"attempt_id"`
	Manifests  []generator.Manifest `json:"manifests"`
}

const attemptFile = "attempt.json"

func (s scheduler) loadAttempt(d delivery) ([]generator.Manifest, error) {
	var saved savedAttempt
	if err := readState(s.stateDir, attemptFile, 32<<20, &saved); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if saved.DeliveryID != d.ID || saved.Attempt != d.Attempts || saved.AttemptID != d.AttemptID {
		return nil, nil
	}
	if len(saved.Manifests) == 0 {
		return nil, errors.New("saved manifest record is empty")
	}
	return saved.Manifests, nil
}

func (s scheduler) saveAttempt(d delivery, manifests []generator.Manifest) error {
	return saveState(s.stateDir, attemptFile, savedAttempt{d.ID, d.Attempts, d.AttemptID, manifests})
}

// Read at most one byte past the limit so a truncated JSON prefix cannot pass.
func readState(dir, name string, limit int64, dst any) error {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit || json.Unmarshal(data, dst) != nil {
		return errors.New("invalid or oversized scheduler state")
	}
	return nil
}

func saveState(dir, name string, value any) error {
	f, err := os.CreateTemp(dir, ".state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(value); err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
