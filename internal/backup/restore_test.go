package backup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// instance writes a minimal data directory and a staging directory with
// different contents, so every file shows which generation it came from.
func instance(t *testing.T) (string, string) {
	t.Helper()
	data := t.TempDir()
	staging := filepath.Join(data, "restore-staging", "restore-test")
	for root, generation := range map[string]string{data: "old", staging: "new"} {
		for _, name := range []string{"keeps.db", "keys/instance.key", "blobs/aa/aa00"} {
			path := filepath.Join(root, name)
			os.MkdirAll(filepath.Dir(path), 0o700)
			os.WriteFile(path, []byte(generation), 0o600)
		}
	}
	return data, staging
}

func content(t *testing.T, path string) string {
	t.Helper()
	read, err := os.ReadFile(path)
	if err != nil {
		return "missing"
	}
	return string(read)
}

// SetRenameForTest lets the external restart test interrupt the real move
// sequence without adding a fault-injection switch to the application.
func SetRenameForTest(t *testing.T, replacement func(string, string) error) {
	original := rename
	rename = replacement
	t.Cleanup(func() { rename = original })
}

// failRename makes the rename numbered failAt (counting from 1) fail, and
// optionally every rename back out of the rollback directory.
func failRename(t *testing.T, failAt int, failReverse bool) {
	t.Helper()
	count := 0
	rename = func(from string, to string) error {
		count++
		if count == failAt {
			return errors.New("injected rename failure")
		}
		if failReverse && strings.Contains(from, rollbackPrefix) {
			return errors.New("injected reverse failure")
		}
		return os.Rename(from, to)
	}
	t.Cleanup(func() { rename = os.Rename })
}

func rollbackDirectories(data string) []string {
	found, _ := filepath.Glob(filepath.Join(data, rollbackPrefix+"*"))
	return found
}

func TestSwapFailureWithWorkingUndoPutsPreviousDataBack(t *testing.T) {
	data, staging := instance(t)
	failRename(t, 7, false)
	rollback, err := Swap(data, staging)
	var rollbackFailed *RollbackError
	if err == nil || errors.As(err, &rollbackFailed) || rollback == "" || CheckRecovery(data) == nil {
		t.Fatalf("expected reversed moves awaiting a checked reopen, got %v", err)
	}
	if content(t, filepath.Join(data, "keeps.db")) != "old" || content(t, filepath.Join(data, "keys/instance.key")) != "old" {
		t.Fatal("previous data is not back in place")
	}
	if err := CompleteRestore(data, rollback); err != nil {
		t.Fatal(err)
	}
	if err := DiscardRollback(rollback); err != nil || len(rollbackDirectories(data)) != 0 {
		t.Fatalf("rollback directory cleanup: %v", err)
	}
}

func TestSwapFailureWithFailingUndoIsReportedAndKeepsTheCopy(t *testing.T) {
	data, staging := instance(t)
	failRename(t, 7, true)
	_, err := Swap(data, staging)
	var rollbackFailed *RollbackError
	if !errors.As(err, &rollbackFailed) || strings.Contains(err.Error(), "was put back") {
		t.Fatalf("a failed rollback was not reported: %v", err)
	}
	if content(t, filepath.Join(rollbackFailed.Location, "keeps.db")) != "old" {
		t.Fatal("the remaining copy of the previous data was not kept where the error says")
	}
}

func TestRecoveryRecordCannotBeOverwrittenOrClearedByAnotherRestore(t *testing.T) {
	data, staging := instance(t)
	earlier := seedEarlierRollbacks(t, data)
	rollback, err := Swap(data, staging)
	if err != nil {
		t.Fatal(err)
	}
	if err := CompleteRestore(data, earlier[0]); err == nil {
		t.Fatal("an earlier generation cleared the recovery record")
	}
	if _, err := Swap(data, staging); err == nil {
		t.Fatal("another swap replaced an unconfirmed restore")
	}
	if err := CheckRestoreOwner(data, rollback); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(rollback, "blobs"), filepath.Join(rollback, "unavailable")); err != nil {
		t.Fatal(err)
	}
	if err := Undo(data, rollback); err == nil || !strings.Contains(err.Error(), "blobs") {
		t.Fatalf("accepted a rollback with no file store: %v", err)
	}
	if CheckRecovery(data) == nil || content(t, filepath.Join(data, "keeps.db")) != "new" || content(t, filepath.Join(rollback, "keeps.db")) != "old" {
		t.Fatal("a partial rollback mixed generations or lost the pending record")
	}
	assertEarlierRollbacksIntact(t, earlier)
}

func TestInvalidRecoveryRecordBlocksMoves(t *testing.T) {
	for _, record := range []string{"", "{", `{"rollback":"rollback-1","staging":"../elsewhere"}`} {
		data, staging := instance(t)
		path := filepath.Join(data, RecoveryFileName)
		if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := CheckRecovery(data); err == nil || !strings.Contains(err.Error(), "cannot read recovery record") {
			t.Fatalf("unexpected diagnostic: %v", err)
		}
		if _, err := Swap(data, staging); err == nil || content(t, path) != record || len(rollbackDirectories(data)) != 0 {
			t.Fatal("a damaged recovery record allowed a swap")
		}
		if content(t, filepath.Join(data, "keeps.db")) != "old" || content(t, filepath.Join(staging, "keeps.db")) != "new" {
			t.Fatal("inventory changed with an unreadable record")
		}
	}
}

func TestUndoChecksEveryStepAndKeepsTheRollbackUntilDiscarded(t *testing.T) {
	data, staging := instance(t)
	rollback, err := Swap(data, staging)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(data, "keeps.db-wal"), []byte("new"), 0o600)
	if err := Undo(data, rollback); err != nil {
		t.Fatal(err)
	}
	if content(t, filepath.Join(data, "keeps.db")) != "old" || content(t, filepath.Join(data, "blobs/aa/aa00")) != "old" {
		t.Fatal("undo did not put the previous data back")
	}
	if content(t, filepath.Join(data, "keeps.db-wal")) != "missing" {
		t.Fatal("the restored database's WAL was left beside the previous database")
	}
	if _, err := os.Stat(rollback); err != nil {
		t.Fatal("undo removed the rollback directory before the caller confirmed the data")
	}
	if err := CompleteRestore(data, rollback); err != nil {
		t.Fatal(err)
	}
	if err := DiscardRollback(rollback); err != nil || len(rollbackDirectories(data)) != 0 {
		t.Fatalf("discard: %v", err)
	}
}

func TestUndoReportsMissingRequiredDataAndFailedRemovals(t *testing.T) {
	data, staging := instance(t)
	rollback, _ := Swap(data, staging)
	os.Remove(filepath.Join(rollback, "keeps.db"))
	if err := Undo(data, rollback); err == nil || !strings.Contains(err.Error(), "keeps.db is missing") {
		t.Fatalf("missing rollback database not reported: %v", err)
	}

	data, staging = instance(t)
	rollback, _ = Swap(data, staging)
	removeAll = func(path string) error {
		if strings.HasSuffix(path, "keys") {
			return errors.New("injected removal failure")
		}
		return os.RemoveAll(path)
	}
	t.Cleanup(func() { removeAll = os.RemoveAll })
	if err := Undo(data, rollback); err == nil || !strings.Contains(err.Error(), "could not clear keys") {
		t.Fatalf("failed removal not reported: %v", err)
	}
	if content(t, filepath.Join(rollback, "keys/instance.key")) != "old" {
		t.Fatal("the previous key was lost after a failed removal")
	}
}

// seedEarlierRollbacks writes kept rollback generations under the names a
// swap in this or the next second would have used before FIX-026.
func seedEarlierRollbacks(t *testing.T, data string) []string {
	t.Helper()
	now := time.Now().UTC()
	var seeded []string
	for _, moment := range []time.Time{now, now.Add(time.Second)} {
		directory := filepath.Join(data, rollbackPrefix+moment.Format(timestampFormat))
		for _, name := range []string{"keeps.db", "keys/instance.key", "blobs/aa/aa00", "sentinel"} {
			path := filepath.Join(directory, name)
			os.MkdirAll(filepath.Dir(path), 0o700)
			os.WriteFile(path, []byte("earlier "+name), 0o600)
		}
		seeded = append(seeded, directory)
	}
	return seeded
}

func assertEarlierRollbacksIntact(t *testing.T, seeded []string) {
	t.Helper()
	for _, directory := range seeded {
		for _, name := range []string{"keeps.db", "keys/instance.key", "blobs/aa/aa00", "sentinel"} {
			if got := content(t, filepath.Join(directory, name)); got != "earlier "+name {
				t.Fatalf("%s/%s was changed or lost: %q", filepath.Base(directory), name, got)
			}
		}
	}
}

func TestSwapNeverReusesAnEarlierRollback(t *testing.T) {
	data, staging := instance(t)
	seeded := seedEarlierRollbacks(t, data)
	failRename(t, 7, false)
	if _, err := Swap(data, staging); err == nil {
		t.Fatal("the injected failure was not reported")
	}
	assertEarlierRollbacksIntact(t, seeded)
	if content(t, filepath.Join(data, "keeps.db")) != "old" {
		t.Fatal("the live database was not put back")
	}
	rename = os.Rename

	data, staging = instance(t)
	seeded = seedEarlierRollbacks(t, data)
	rollback, err := Swap(data, staging)
	if err != nil {
		t.Fatal(err)
	}
	assertEarlierRollbacksIntact(t, seeded)
	for _, earlier := range seeded {
		if rollback == earlier {
			t.Fatal("the new rollback reused an earlier directory")
		}
	}
	if content(t, filepath.Join(rollback, "keeps.db")) != "old" || content(t, filepath.Join(data, "keeps.db")) != "new" {
		t.Fatal("the swap did not keep the previous data in its own directory")
	}
}

func TestSwapLeavesLiveDataAloneWhenNoRollbackDirectoryCanBeMade(t *testing.T) {
	data, staging := instance(t)
	os.Chmod(data, 0o500)
	t.Cleanup(func() { os.Chmod(data, 0o700) })
	if _, err := Swap(data, staging); err == nil {
		t.Skip("running with permissions that ignore directory modes")
	}
	os.Chmod(data, 0o700)
	if content(t, filepath.Join(data, "keeps.db")) != "old" || content(t, filepath.Join(data, "keys/instance.key")) != "old" || content(t, filepath.Join(data, "blobs/aa/aa00")) != "old" {
		t.Fatal("live data changed although no rollback directory could be made")
	}
}
