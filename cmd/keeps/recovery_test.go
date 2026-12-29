package main

import (
	"bytes"
	"database/sql"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiulian25/keeps/internal/config"
)

// bootstrap-code goes through the same application open as serve and writes a
// new verifier on our unclaimed fixtures. Its stdout is always discarded.
func TestRecoveryRestart(t *testing.T) {
	if flag.Arg(0) == "restart-fixture" && os.Getenv("KEEPS_TEST_RESTART") == "1" {
		if os.Getenv(config.EnvironmentDataDirectory) == "" {
			t.Fatal("missing test data directory")
		}
		os.Args = []string{os.Args[0], "bootstrap-code"}
		main()
		return
	}

	broken, incoming := seedRestoreInventory(t, t.TempDir(), "incoming", failRestoreEvent)
	failedRestore := writeRestoreArchive(t, broken)
	valid, replacement := seedRestoreInventory(t, t.TempDir(), "replacement", "")
	cleanRestore := writeRestoreArchive(t, valid)

	t.Run("fresh target", func(t *testing.T) {
		data := t.TempDir()
		_, rollback := runRestoreCLI(t, data, failedRestore, "event fault")
		checkRestart(t, data, rollback)
		// A second restore must not replace the evidence of the pending one.
		runRestoreCLI(t, data, cleanRestore, "recovery needed")
		incoming.check(t, data, 2, 0)

		// Simulate an operator moving the surviving components aside for
		// inspection. Another restart must not initialize replacements.
		saved := t.TempDir()
		components := []string{config.DatabaseFileName, config.KeyDirectoryName, config.BlobDirectoryName}
		for _, name := range components {
			if err := os.Rename(filepath.Join(data, name), filepath.Join(saved, name)); err != nil {
				t.Fatal(err)
			}
		}
		restartCLI(t, data, rollback)
		for _, name := range components {
			if _, err := os.Stat(filepath.Join(data, name)); !os.IsNotExist(err) {
				t.Fatalf("unexpected initialization of %s during recovery: %v", name, err)
			}
		}
		incoming.check(t, saved, 2, 0)
	})

	t.Run("previous database moved back but reopen failed", func(t *testing.T) {
		data := t.TempDir()
		previous, original := seedRestoreInventory(t, data, "original", "UPDATE schema_migrations SET version = 999999 WHERE version = 1")
		if err := previous.Close(); err != nil {
			t.Fatal(err)
		}
		_, rollback := runRestoreCLI(t, data, failedRestore, "event fault")
		checkRestart(t, data, rollback)
		original.check(t, data, 2, 0)
		if _, err := os.Stat(filepath.Join(rollback, config.DatabaseFileName)); !os.IsNotExist(err) {
			t.Fatalf("previous database should already be back in the live location: %v", err)
		}
	})

	t.Run("success and checked rollback with an older retained copy", func(t *testing.T) {
		data := t.TempDir()
		previous, original := seedRestoreInventory(t, data, "original", "")
		if err := previous.Close(); err != nil {
			t.Fatal(err)
		}
		_, retained := runRestoreCLI(t, data, cleanRestore, "")
		checkRestart(t, data, "")
		runRestoreCLI(t, data, failedRestore, "put back and checked")
		checkRestart(t, data, "")
		replacement.check(t, data, 0, 1)
		original.check(t, retained, 2, 0)
	})
}

func checkRestart(t *testing.T, data, pending string) {
	t.Helper()
	verifier := func() []byte {
		t.Helper()
		db, err := sql.Open("sqlite", "file:"+filepath.Join(data, config.DatabaseFileName)+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var value []byte
		if err := db.QueryRow("SELECT code_verifier FROM bootstrap_state WHERE id = 1").Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := verifier()
	restartCLI(t, data, pending)
	if changed := !bytes.Equal(before, verifier()); changed != (pending == "") {
		t.Fatalf("unexpected bootstrap write state after restart, changed=%v, pending=%q", changed, pending)
	}
}

func restartCLI(t *testing.T, data, pending string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRecoveryRestart$", "--", "restart-fixture")
	cmd.Env = []string{"KEEPS_TEST_RESTART=1", "APP_ORIGIN=https://keeps.example.com", "KEEPS_DATA_DIR=" + data, "TMPDIR=" + t.TempDir()}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if pending == "" {
		if err != nil {
			t.Fatalf("restart after a confirmed restore outcome: %v: %s", err, stderr.String())
		}
		return
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("expected startup refusal, got %v: %s", err, stderr.String())
	}
	message := stderr.String()
	for _, want := range []string{"recovery needed", pending, config.DatabaseFileName, config.KeyDirectoryName, config.BlobDirectoryName, "docs/recovery.md"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q in restart diagnostics: %s", want, message)
		}
	}
	if !strings.Contains(strings.ReplaceAll(message, pending, ""), data) {
		t.Fatalf("missing live location in restart diagnostics: %s", message)
	}
}
