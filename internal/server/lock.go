package server

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/aiulian25/keeps/internal/backup"
	"github.com/aiulian25/keeps/internal/config"
)

const lockFileName = "keeps.lock"

var ErrInstanceRunning = errors.New("Keeps is running. Stop it first (docker compose stop keeps), then run this command again")

// AcquireInstanceLock takes an exclusive lock on the data directory. The
// server holds it while running; restore and recover-admin need it too, so
// they cannot change data underneath a live server.
func AcquireInstanceLock(configuration config.Configuration) (func(), error) {
	if err := backup.CheckRecovery(configuration.DataDirectory); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(configuration.DataDirectory, lockFileName), os.O_CREATE|os.O_RDWR, config.FileMode)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, ErrInstanceRunning
	}
	return func() {
		syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		file.Close()
	}, nil
}

// Online CLI commands can coexist with serve. A shared lock on the volume
// directory keeps their startup checks and database use on one side of a
// restore. Both restore paths take the exclusive side before swapping.
func AcquireOnlineLock(data string) (func(), error) {
	return lockVolume(data, syscall.LOCK_SH)
}

func AcquireRestoreLock(data string) (func(), error) {
	return lockVolume(data, syscall.LOCK_EX)
}

func lockVolume(data string, mode int) (func(), error) {
	dir, err := os.Open(data)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), mode|syscall.LOCK_NB); err != nil {
		dir.Close()
		return nil, errors.New("another command is using the data volume. Try again when it finishes")
	}
	if err := backup.CheckRecovery(data); err != nil {
		dir.Close()
		return nil, err
	}
	return func() { dir.Close() }, nil
}
