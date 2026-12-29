package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/aiulian25/keeps/internal/config"
)

// An oversized original used to produce an "incomplete" archive that the
// reader could never use. A nonzero exit alone does not prove cleanup.
func TestBackupCommandRejectsOversizedBlob(t *testing.T) {
	if os.Getenv("KEEPS_TEST_BACKUP_CLI") == "1" && flag.Arg(0) == "backup" {
		os.Args = append([]string{os.Args[0]}, flag.Args()...)
		main()
		return
	}

	data := t.TempDir()
	app, _ := seedRestoreInventory(t, data, "oversized", "")
	var key string
	if err := app.Store.Database.QueryRow("SELECT storage_key FROM attachments").Scan(&key); err != nil {
		t.Fatal(err)
	}
	path, err := app.Blobs.Path(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, config.AttachmentMaximumBytes+1); err != nil {
		t.Fatal(err)
	}

	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "backup.age")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBackupCommandRejectsOversizedBlob$", "--",
		"backup", "--recipient", identity.Recipient().String(), "--output", output)
	cmd.Env = []string{"KEEPS_TEST_BACKUP_CLI=1", "APP_ORIGIN=https://keeps.example.com", "KEEPS_DATA_DIR=" + data, "TMPDIR=" + t.TempDir()}
	result, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(result), "limit") || strings.Contains(string(result), "Backup written") {
		t.Errorf("expected a backup limit error without a success message, got %v: %s", err, result)
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		t.Fatalf("failed backup left an output file or could not confirm cleanup: %v", err)
	}
}
