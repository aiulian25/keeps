package backup_test

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiulian25/keeps/internal/backup"
	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/server"
)

func recoveryConfig(dir string) config.Configuration {
	return config.Configuration{Origin: &url.URL{Scheme: "https", Host: "keeps.example.com"}, DataDirectory: dir}
}

// Interrupt in a separate process so neither deferred cleanup nor in-memory
// gates can help the next process. Both generations are openable installations.
func TestInterruptedSwapRestart(t *testing.T) {
	const interrupted = 73
	if data := os.Getenv("KEEPS_TEST_SWAP_VOLUME"); data != "" && flag.Arg(0) == "swap-fixture" {
		halt := flag.Arg(1)
		stage := filepath.Join(data, config.StagingDirectoryName, "restore-test")
		var rollback string
		switch halt {
		case "restart":
			app, err := server.Open(t.Context(), recoveryConfig(data))
			if err == nil {
				app.Close()
				t.Fatal("startup accepted an unconfirmed restore")
			}
			fmt.Println(err)
			return
		case "undo 1", "undo 2", "undo 3":
			var err error
			rollback, err = backup.Swap(data, stage)
			if err != nil {
				t.Fatal(err)
			}
			halt = strings.TrimPrefix(halt, "undo ")
		case "1", "2", "3", "4", "5", "6", "failed reverse":
		default:
			t.Fatal("unexpected interruption step")
		}
		count := 0
		backup.SetRenameForTest(t, func(from, to string) error {
			if halt == "failed reverse" && filepath.Base(from) == "keys" && filepath.Dir(from) != data {
				return errors.New("injected move failure")
			}
			err := os.Rename(from, to)
			if err == nil {
				count++
				if fmt.Sprint(count) == halt {
					os.Exit(interrupted)
				}
			}
			return err
		})
		if rollback != "" {
			err := backup.Undo(data, rollback)
			t.Fatalf("undo did not stop at move %s: %v", halt, err)
		}
		_, err := backup.Swap(data, stage)
		var failed *backup.RollbackError
		if halt != "failed reverse" || !errors.As(err, &failed) {
			t.Fatalf("unexpected swap result at %s: %v", halt, err)
		}
		return
	}

	// First move the old database, key directory and blobs out, then move
	// the new ones in. The third and sixth interruptions leave, respectively,
	// an empty and a fully populated live directory. Also stop after each
	// previous component is moved back, before the caller verifies it.
	for _, step := range []string{"1", "2", "3", "4", "5", "6", "failed reverse", "undo 1", "undo 2", "undo 3"} {
		t.Run(step, func(t *testing.T) {
			data := t.TempDir()
			stage := filepath.Join(data, config.StagingDirectoryName, "restore-test")
			for _, root := range []string{data, stage} {
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}
				app, err := server.Open(t.Context(), recoveryConfig(root))
				if err != nil {
					t.Fatal(err)
				}
				if err := app.Close(); err != nil {
					t.Fatal(err)
				}
			}
			child := func(mode string, exit int) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInterruptedSwapRestart$", "--", "swap-fixture", mode)
				cmd.Env = []string{"KEEPS_TEST_SWAP_VOLUME=" + data, "TMPDIR=" + t.TempDir()}
				output, err := cmd.CombinedOutput()
				if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exit {
					t.Fatalf("%s child: %v: %s", mode, err, output)
				}
				return string(output)
			}
			if step == "failed reverse" {
				child(step, 0)
			} else {
				child(step, interrupted)
			}
			rollbacks, err := filepath.Glob(filepath.Join(data, "rollback-*"))
			if err != nil || len(rollbacks) != 1 {
				t.Fatalf("expected one affected directory: %v, %v", rollbacks, err)
			}
			rollback := rollbacks[0]
			components := []string{"keeps.db", "keeps.db-wal", "keeps.db-shm", "keys/instance.key", "blobs"}
			expected := map[string]string{}
			for _, root := range []string{data, rollback, stage} {
				for _, component := range components {
					path := filepath.Join(root, component)
					if _, err := os.Lstat(path); err == nil {
						expected[path] = "present"
					} else if os.IsNotExist(err) {
						expected[path] = "absent"
					} else {
						t.Fatal(err)
					}
				}
			}
			message := child("restart", 0)
			if !strings.Contains(message, "recovery needed") {
				t.Fatal(message)
			}
			for _, root := range []string{data, rollback, stage} {
				_, section, found := strings.Cut(message, "directory "+root+"\n")
				if !found {
					t.Fatalf("missing location %s in %s", root, message)
				}
				section, _, _ = strings.Cut(section, "directory ")
				for _, component := range components {
					path := filepath.Join(root, component)
					want := expected[path]
					if !strings.Contains(section, component+" "+want) {
						t.Fatalf("wrong location for %s, expected %s: %s", path, want, message)
					}
					if _, err := os.Lstat(path); (err == nil) != (want == "present") {
						t.Fatalf("startup changed %s", path)
					}
				}
			}
		})
	}
}
