package deployscheduler

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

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
		return nil, errors.New("запись о сохранённых манифестах пуста")
	}
	// Выпуск, прерванный до обновления чарта, нужно пересобрать с изоляцией.
	for _, m := range saved.Manifests {
		if m.Kind == "NetworkPolicy" && m.Name == "project-internal" {
			return saved.Manifests, nil
		}
	}
	return nil, nil
}

func (s scheduler) saveAttempt(d delivery, manifests []generator.Manifest) error {
	return saveState(s.stateDir, attemptFile, savedAttempt{d.ID, d.Attempts, d.AttemptID, manifests})
}

// Читаем лишний байт, чтобы не принять обрезанный JSON за полный документ.
func readState(dir, name string, limit int64, dst any) error {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit || json.Unmarshal(data, dst) != nil {
		return errors.New("данные состояния планировщика повреждены или превышают допустимый размер")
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

func lockScheduler(stateDir string) (*os.File, error) {
	path := filepath.Join(stateDir, "scheduler.lock")
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, errors.New("не удалось открыть файл блокировки состояния планировщика")
	}
	file := os.NewFile(uintptr(fd), path)
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("для блокировки состояния планировщика нужен обычный файл")
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, errors.New("каталог состояния планировщика уже заблокирован или недоступен для блокировки")
	}
	return file, nil
}
