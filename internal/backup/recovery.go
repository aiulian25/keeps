package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aiulian25/keeps/internal/config"
)

// RecoveryFileName is outside all the directories moved by Swap and Undo.
const RecoveryFileName = "restore-pending.json"

// Store paths relative to the volume so it can be inspected on another host.
// The file is written once, before the first move. A crash can occur on either
// side of any rename, so the filesystem itself tells us which moves survived.
type recoveryRecord struct {
	Rollback string `json:"rollback"`
	Staging  string `json:"staging"`
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func beginRecovery(data, rollback, staging string) error {
	record := recoveryRecord{}
	if rollback != "" {
		record.Rollback = filepath.Base(rollback)
		relative, err := filepath.Rel(data, staging)
		if err != nil || !filepath.IsLocal(relative) || relative == "." {
			return errors.New("restore staging must be inside the data directory")
		}
		record.Staging = relative
	}
	return writeRecovery(data, record)
}

func writeRecovery(data string, record recoveryRecord) error {
	// Never replace a pending record, including an unreadable one. A short
	// write or sync error also prevents the swap from proceeding.
	file, err := os.OpenFile(filepath.Join(data, RecoveryFileName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, config.FileMode)
	if err != nil {
		return err
	}
	err = json.NewEncoder(file).Encode(record)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return syncDirectory(data)
}

// EnsureRecovery also covers a failed reopen before Swap could start. Leave
// any existing record intact, since it identifies the affected generation.
func EnsureRecovery(data string) error {
	err := beginRecovery(data, "", "")
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

func readRecovery(data string) (recoveryRecord, error) {
	path := filepath.Join(data, RecoveryFileName)
	info, err := os.Lstat(path)
	if err != nil {
		return recoveryRecord{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return recoveryRecord{}, errors.New("invalid recovery file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return recoveryRecord{}, err
	}
	var record recoveryRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return recoveryRecord{}, err
	}
	if record.Rollback != "" || record.Staging != "" {
		if filepath.Base(record.Rollback) != record.Rollback || !strings.HasPrefix(record.Rollback, rollbackPrefix) ||
			!filepath.IsLocal(record.Staging) || record.Staging == "." {
			return recoveryRecord{}, errors.New("invalid recovery locations")
		}
	}
	return record, nil
}

// CheckRecovery is read-only. A retained rollback directory by itself is
// normal after success. Only the outstanding record prevents startup.
func CheckRecovery(data string) error {
	record, err := readRecovery(data)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var message strings.Builder
	fmt.Fprintf(&message, "recovery needed. Leave the service stopped. Preserve the whole data volume. See docs/recovery.md and %s", filepath.Join(data, RecoveryFileName))
	if err != nil {
		fmt.Fprintf(&message, " (cannot read recovery record: %v)", err)
	}
	describeLocation(&message, "data directory", data)
	if record.Rollback != "" {
		describeLocation(&message, "rollback directory", filepath.Join(data, record.Rollback))
		describeLocation(&message, "staging directory", filepath.Join(data, record.Staging))
	}
	return errors.New(message.String())
}

func describeLocation(message *strings.Builder, label, directory string) {
	fmt.Fprintf(message, "\n%s %s", label, directory)
	db := config.DatabaseFileName
	for _, name := range []string{db, db + walSuffix, db + sharedMemorySuffix, filepath.Join(config.KeyDirectoryName, config.InstanceKeyFileName), config.BlobDirectoryName} {
		_, err := os.Lstat(filepath.Join(directory, name))
		state := "present"
		if errors.Is(err, os.ErrNotExist) {
			state = "absent"
		} else if err != nil {
			state = "unknown"
		}
		fmt.Fprintf(message, "\n  %s %s", name, state)
	}
}

// CheckRestoreOwner permits only the current swap's lock holder to reopen
// the data or clear the guard. Normal startup never takes this path.
func CheckRestoreOwner(data, rollback string) error {
	_, err := matchingRecord(data, rollback)
	return err
}

func matchingRecord(data, rollback string) (recoveryRecord, error) {
	record, err := readRecovery(data)
	if err != nil {
		return recoveryRecord{}, fmt.Errorf("cannot verify restore record: %w", err)
	}
	if record.Rollback == "" || filepath.Join(data, record.Rollback) != filepath.Clean(rollback) {
		return recoveryRecord{}, errors.New("the recovery record belongs to a different restore")
	}
	return record, nil
}

// CompleteRestore is called only after finalization or a checked rollback.
// Persist the moves before allowing a new process to use the data.
func CompleteRestore(data, rollback string) error {
	record, err := matchingRecord(data, rollback)
	if err != nil {
		return err
	}
	if err := CheckRestoreFiles(data); err != nil {
		return err
	}
	for _, directory := range []string{rollback, data} {
		if err := syncDirectory(directory); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(data, RecoveryFileName)); err != nil {
		return err
	}
	if err := syncDirectory(data); err != nil {
		// A failed final sync leaves the deletion uncertain. Re-arm the
		// guard with the same locations while the volume is still locked.
		return errors.Join(err, writeRecovery(data, record))
	}
	return nil
}
