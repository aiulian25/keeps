package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"filippo.io/age"

	"github.com/aiulian25/keeps/internal/backup"
	"github.com/aiulian25/keeps/internal/config"
)

func TestVerifyBackupScratch(t *testing.T) {
	archive, identity := largeVerificationFixture(t, t.TempDir())
	args := []string{archive, "--identity-file", identity}
	data, override := t.TempDir(), t.TempDir()
	t.Setenv(config.EnvironmentOrigin, "")
	t.Setenv(config.EnvironmentDataDirectory, data)
	t.Setenv("TMPDIR", "")
	if got := verificationScratchDirectory(); got != data {
		t.Fatalf("scratch directory %q, want %q", got, data)
	}
	if err := verifyBackupCommand(args); err != nil {
		t.Fatal(err)
	}

	// An explicit TMPDIR must win, including when it is unusable. Do not
	// silently write a plaintext copy elsewhere on failure.
	t.Setenv("TMPDIR", filepath.Join(override, "missing"))
	err := verifyBackupCommand(args)
	if !errors.Is(err, backup.ErrDestination) || !strings.Contains(err.Error(), override) || strings.Contains(err.Error(), "NOT usable") {
		t.Fatalf("unavailable override: %v", err)
	}
	t.Setenv("TMPDIR", override)
	if err := verifyBackupCommand(args); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(archive, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := verifyBackupCommand(args); !errors.Is(err, backup.ErrDamaged) || errors.Is(err, backup.ErrDestination) {
		t.Fatalf("truncated archive: %v", err)
	}
	for _, dir := range []string{data, override} {
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatalf("verification left files in %s: %v, %v", dir, files, err)
		}
	}
}

func TestVerificationSpaceDiagnostic(t *testing.T) {
	for _, cause := range []error{syscall.ENOSPC, syscall.EDQUOT} {
		err := verificationError("/scratch", fmt.Errorf("%w: %w", backup.ErrDestination, cause))
		for _, want := range []string{"space", "/scratch", "TMPDIR"} {
			if !strings.Contains(err.Error(), want) || !errors.Is(err, cause) || strings.Contains(err.Error(), "NOT usable") {
				t.Fatalf("scratch capacity reported incorrectly: %v", err)
			}
		}
	}
}

// largeVerificationFixture makes the SQLite entry itself exceed the 64 MiB
// tmpfs in the published recipes. Attachments are streamed during verification.
func largeVerificationFixture(t *testing.T, dir string) (archivePath, identityPath string) {
	t.Helper()
	source, err := os.MkdirTemp(dir, "source-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(source)
	app, _ := seedRestoreInventory(t, source, "verification fixture", "CREATE TABLE padding (payload BLOB)")
	defer app.Close()

	const target = 65 << 20
	db := app.Store.Database
	var pageSize, pages, free int
	if err := db.QueryRow("SELECT page_size, page_count, freelist_count FROM pragma_page_size, pragma_page_count, pragma_freelist_count").Scan(&pageSize, &pages, &free); err != nil {
		t.Fatal(err)
	}
	// Each SQLite overflow page uses four bytes for the next page number.
	// The row header fits on the existing root page. Reuse free pages first.
	payload := (target/pageSize - pages + free) * (pageSize - 4)
	if _, err := db.Exec("INSERT INTO padding VALUES (zeroblob(?))", payload); err != nil {
		t.Fatal(err)
	}

	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	identityPath = filepath.Join(dir, "identity.txt")
	if err := os.WriteFile(identityPath, []byte(identity.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath = filepath.Join(dir, "backup.keeps.age")
	file, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := app.WriteBackup(t.Context(), file, identity.Recipient())
	if closeErr := file.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || !manifest.Complete() {
		t.Fatalf("creating verification fixture: %v", err)
	}
	for _, entry := range manifest.Files {
		if entry.Path == config.DatabaseFileName {
			if entry.Size != target {
				t.Fatalf("SQLite entry size %d, want %d", entry.Size, target)
			}
			return archivePath, identityPath
		}
	}
	t.Fatal("verification fixture has no database")
	return "", ""
}
