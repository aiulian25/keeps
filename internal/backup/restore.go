package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"filippo.io/age"

	"github.com/aiulian25/keeps/internal/config"
)

const (
	rollbackPrefix     = "rollback-"
	timestampFormat    = "20060102T150405Z"
	walSuffix          = "-wal"
	sharedMemorySuffix = "-shm"
	shardLength        = 2
)

// Stage decrypts, validates and extracts an archive into a fresh staging
// directory. Live data is never touched; on any error staging is removed.
func Stage(ctx context.Context, dataDirectory string, source io.Reader, identity age.Identity) (string, Manifest, error) {
	return newArchiveBudget().stage(ctx, dataDirectory, source, identity)
}

func (budget archiveBudget) stage(ctx context.Context, dataDirectory string, source io.Reader, identity age.Identity) (string, Manifest, error) {
	stagingRoot := filepath.Join(dataDirectory, config.StagingDirectoryName)
	if err := os.MkdirAll(stagingRoot, stagedDirectoryMode); err != nil {
		return "", Manifest{}, err
	}
	staging, err := os.MkdirTemp(stagingRoot, "restore-")
	if err != nil {
		return "", Manifest{}, err
	}
	manifest, err := budget.read(ctx, source, identity, staging, extractEverything)
	if err == nil {
		err = CheckDatabase(ctx, filepath.Join(staging, databasePath))
	}
	if err != nil {
		os.RemoveAll(staging)
		return "", Manifest{}, err
	}
	if err := os.MkdirAll(filepath.Join(staging, "blobs"), stagedDirectoryMode); err != nil {
		os.RemoveAll(staging)
		return "", Manifest{}, err
	}
	if err := checkReferences(ctx, staging, &manifest); err != nil {
		os.RemoveAll(staging)
		return "", Manifest{}, err
	}
	return staging, manifest, nil
}

// checkReferences compares the database in directory with the archive's
// verified entries, so an archive that silently lacks a file (an old or
// altered manifest) or holds an original whose bytes differ from its upload
// record is reported as incomplete. Read has already proved every listed
// entry is present with the hash the manifest records, so no file needs to
// be read again; staging and Verify use it alike.
func checkReferences(ctx context.Context, directory string, manifest *Manifest) error {
	database := filepath.Join(directory, databasePath)
	_, keys, err := inspectSnapshot(ctx, database)
	if err != nil {
		return ErrDamaged
	}
	originals, err := recordedOriginals(ctx, database)
	if err != nil {
		return ErrDamaged
	}
	archived := map[string]FileEntry{}
	for _, entry := range manifest.Files {
		archived[entry.Path] = entry
	}
	var missing, damaged []string
	for _, key := range keys {
		entry, present := archived[blobPrefix+shard(key)+"/"+key]
		if !present {
			missing = append(missing, key)
			continue
		}
		if originals.damaged(key, entry) {
			damaged = append(damaged, key)
		}
	}
	manifest.Missing, manifest.Damaged = missing, damaged
	manifest.MissingFiles, err = describeMissing(ctx, database, missing, damaged)
	return err
}

func shard(key string) string {
	if len(key) < shardLength {
		return key
	}
	return key[:shardLength]
}

type move struct {
	from string
	to   string
}

// rename and removeAll are replaced in tests to inject filesystem failures.
var (
	rename    = os.Rename
	removeAll = os.RemoveAll
)

// RollbackError means a restore failed and putting the previous data back
// failed too. Components may now be split between the recorded locations.
type RollbackError struct {
	Cause    error
	Rollback error
	Location string
}

func (e *RollbackError) Error() string {
	return fmt.Sprintf("%v. Putting the previous data back also failed (%v). Inspect the live data and %s", e.Cause, e.Rollback, e.Location)
}

func (e *RollbackError) Unwrap() error { return e.Cause }

// Swap replaces the live database, key and files with the staged ones. The
// previous data is kept in a rollback directory; if any step fails, every
// completed move is reversed. A nonempty return path always requires a
// checked reopen and CompleteRestore, even if the moves were reversed.
// RollbackError instead requires manual recovery. The caller holds the
// restore lock and must close the database before calling Swap.
func Swap(dataDirectory string, staging string) (string, error) {
	if err := CheckRecovery(dataDirectory); err != nil {
		return "", err
	}
	// A new, private directory for every swap: an earlier rollback kept from
	// the same second must never be reused, overwritten or removed.
	rollback, err := os.MkdirTemp(dataDirectory, rollbackPrefix+time.Now().UTC().Format(timestampFormat)+"-")
	if err != nil {
		return "", err
	}
	if err := beginRecovery(dataDirectory, rollback, staging); err != nil {
		if pending := CheckRecovery(dataDirectory); pending != nil {
			return "", errors.Join(err, pending)
		}
		os.Remove(rollback)
		return "", fmt.Errorf("cannot record pending restore: %w", err)
	}
	live := func(name string) string { return filepath.Join(dataDirectory, name) }
	plan := []move{
		{live(config.DatabaseFileName), filepath.Join(rollback, config.DatabaseFileName)},
		{live(config.DatabaseFileName + walSuffix), filepath.Join(rollback, config.DatabaseFileName+walSuffix)},
		{live(config.DatabaseFileName + sharedMemorySuffix), filepath.Join(rollback, config.DatabaseFileName+sharedMemorySuffix)},
		{live(config.KeyDirectoryName), filepath.Join(rollback, config.KeyDirectoryName)},
		{live(config.BlobDirectoryName), filepath.Join(rollback, config.BlobDirectoryName)},
		{filepath.Join(staging, databasePath), live(config.DatabaseFileName)},
		{filepath.Join(staging, "keys"), live(config.KeyDirectoryName)},
		{filepath.Join(staging, "blobs"), live(config.BlobDirectoryName)},
	}
	var done []move
	for _, step := range plan {
		err := rename(step.from, step.to)
		// Old files can be absent on a fresh volume. Every staged component
		// is required, or reopening could initialize a blank installation.
		if errors.Is(err, os.ErrNotExist) && filepath.Dir(step.from) == filepath.Clean(dataDirectory) {
			if _, sourceErr := os.Lstat(step.from); errors.Is(sourceErr, os.ErrNotExist) {
				continue
			}
		}
		if err != nil {
			cause := fmt.Errorf("restore swap failed: %w", err)
			if undoErr := undo(done); undoErr != nil {
				return "", &RollbackError{Cause: cause, Rollback: undoErr, Location: rollback}
			}
			return rollback, cause
		}
		done = append(done, step)
	}
	removeAll(staging)
	return rollback, nil
}

// undo reverses completed moves, newest first, and reports every failure.
func undo(done []move) error {
	var failures []error
	for index := len(done) - 1; index >= 0; index-- {
		if err := rename(done[index].to, done[index].from); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// CheckRestoreFiles checks the required components before opening either
// generation. The ordinary open path can create missing files and directories.
func CheckRestoreFiles(directory string) error {
	for _, name := range []string{config.DatabaseFileName, filepath.Join(config.KeyDirectoryName, config.InstanceKeyFileName), config.BlobDirectoryName} {
		info, err := os.Lstat(filepath.Join(directory, name))
		if err != nil {
			return fmt.Errorf("%s is missing from %s: %w", name, directory, err)
		}
		if name == config.BlobDirectoryName {
			if !info.IsDir() {
				return fmt.Errorf("invalid blob directory in %s", directory)
			}
		} else if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("invalid %s in %s", name, directory)
		}
	}
	return nil
}

// Undo moves rollback data back into place after a failed post-swap step.
// Check the entire previous set before removing anything. Only the SQLite
// sidecars are optional. The caller verifies the result before clearing the
// recovery record and discarding the rollback directory.
func Undo(dataDirectory string, rollback string) error {
	if err := CheckRestoreOwner(dataDirectory, rollback); err != nil {
		return err
	}
	if err := CheckRestoreFiles(rollback); err != nil {
		return err
	}
	var failures []error
	for _, name := range []string{config.DatabaseFileName, config.KeyDirectoryName, config.BlobDirectoryName} {
		saved := filepath.Join(rollback, name)
		live := filepath.Join(dataDirectory, name)
		if err := removeAll(live); err != nil {
			failures = append(failures, fmt.Errorf("could not clear %s: %w", name, err))
			continue
		}
		if err := rename(saved, live); err != nil {
			failures = append(failures, fmt.Errorf("could not move %s back: %w", name, err))
		}
	}
	for _, suffix := range []string{walSuffix, sharedMemorySuffix} {
		name := config.DatabaseFileName + suffix
		live := filepath.Join(dataDirectory, name)
		if err := removeAll(live); err != nil {
			failures = append(failures, fmt.Errorf("could not clear %s: %w", name, err))
			continue
		}
		err := rename(filepath.Join(rollback, name), live)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("could not move %s back: %w", name, err))
		}
	}
	return errors.Join(failures...)
}

// DiscardRollback removes a rollback directory once the data it protected
// is no longer needed.
func DiscardRollback(rollback string) error {
	return removeAll(rollback)
}
