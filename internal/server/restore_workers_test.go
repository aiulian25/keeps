package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/aiulian25/keeps/internal/backup"
	"github.com/aiulian25/keeps/internal/store"
)

// probeWorker stands in for any background writer. Each generation writes
// rows tagged with its number until it is cancelled.
type probeWorker struct {
	application *Application
	generations atomic.Int64
	running     atomic.Int64
}

func (p *probeWorker) Routes(*http.ServeMux, func(http.Handler) http.Handler) {}

func (p *probeWorker) RunBackground(ctx context.Context) {
	generation := p.generations.Add(1)
	p.running.Add(1)
	defer p.running.Add(-1)
	for index := 0; ; index++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Millisecond):
		}
		p.application.Store.Database.Exec(`INSERT INTO audit_events (household_id, user_id, kind, detail, created_at) VALUES (0, 0, 'probe', ?, ?)`,
			fmt.Sprintf("generation-%d", generation), store.Now())
	}
}

func TestRestorePausesEveryWorkerAndRecoversRestoredImports(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	application := server.application
	client.createItem(map[string]any{"name": "In the backup"})
	var householdID, userID int64
	application.Store.Database.QueryRow(`SELECT household_id, id FROM users LIMIT 1`).Scan(&householdID, &userID)
	application.Store.Database.Exec(`INSERT INTO imports (id, household_id, user_id, source_url, state, attempts, expires_at, created_at, updated_at)
		VALUES ('interrupted', ?, ?, 'https://shop.example/x', 'running', ?, '2999-01-01T00:00:00Z', ?, ?)`, householdID, userID, 99, store.Now(), store.Now())
	archive := client.fetchDownload("/api/v1/backups", map[string]string{"passphrase": backupPassphrase})

	probe := &probeWorker{application: application}
	application.modules = append(application.modules, probe)
	ctx, cancel := context.WithCancel(context.Background())
	application.startBackground(ctx)
	t.Cleanup(func() {
		cancel()
		application.pauseBackground()
	})
	time.Sleep(30 * time.Millisecond)

	if result := client.restore(archive.Body, backupPassphrase); result.Status != http.StatusOK {
		t.Fatalf("restore: %d %s", result.Status, result.Body)
	}
	if err := backup.CheckRecovery(application.Configuration.DataDirectory); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	var oldGeneration int
	application.Store.Database.QueryRow(`SELECT count(*) FROM audit_events WHERE kind = 'probe' AND detail = 'generation-1'`).Scan(&oldGeneration)
	if oldGeneration != 0 {
		t.Fatalf("a worker from before the restore wrote %d rows into the restored data", oldGeneration)
	}
	var newGeneration int
	application.Store.Database.QueryRow(`SELECT count(*) FROM audit_events WHERE kind = 'probe' AND detail = 'generation-2'`).Scan(&newGeneration)
	if newGeneration == 0 {
		t.Fatal("the probe never wrote, so this test proves nothing")
	}
	if probe.generations.Load() != 2 || probe.running.Load() != 1 {
		t.Fatalf("workers were not restarted exactly once: %d generations, %d running", probe.generations.Load(), probe.running.Load())
	}
	var state, errorCode string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		application.Store.Database.QueryRow(`SELECT state, error_code FROM imports WHERE id = 'interrupted'`).Scan(&state, &errorCode)
		if state != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if state != "failed" || errorCode == "" {
		t.Fatalf("a restored running import was left stuck: %s %q", state, errorCode)
	}
	var sessions int
	application.Store.Database.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions)
	if sessions != 0 {
		t.Fatal("sessions survived the restore")
	}
}

func TestBrowserRejectsInvalidBackupKeyBeforeSwap(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	archive := client.fetchDownload("/api/v1/backups", map[string]string{"passphrase": backupPassphrase})
	identity, err := age.NewScryptIdentity(backupPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	client.createItem(map[string]any{"name": "After the backup"})

	var attempted atomic.Bool
	swapData = func(string, string) (string, error) {
		attempted.Store(true)
		return "", errors.New("invalid key reached swap")
	}
	t.Cleanup(func() { swapData = backup.Swap })
	for _, size := range []int{31, 33} {
		// rewriteArchive also updates the manifest's size and checksum.
		broken := rewriteArchive(t, archive.Body, func(name string, content []byte) ([]byte, bool) {
			if name == "keys/instance.key" {
				return bytes.Repeat([]byte{1}, size), true
			}
			return content, true
		})
		if _, err := backup.Verify(t.Context(), bytes.NewReader(broken), identity, t.TempDir()); !errors.Is(err, backup.ErrInvalidKey) {
			t.Errorf("verification with %d-byte key: %v", size, err)
		}
		// Consent for missing attachments cannot waive the key requirement.
		result := client.restoreAccepting(broken, true)
		if attempted.Load() || result.Status != http.StatusBadRequest || result.code() != "backup_damaged" {
			t.Fatalf("%d-byte key: attempted swap=%t, response %d %s", size, attempted.Load(), result.Status, result.Body)
		}
	}
	if itemCount(server, "After the backup") != 1 || client.do(http.MethodGet, "/api/v1/items", nil).Status != http.StatusOK {
		t.Fatal("rejecting the invalid keys changed the live installation or signed out the user")
	}
}

// Include a trigger only in the backup. It fires after the restored database
// and key have opened and FinishRestore has deleted the replacement sessions.
func backupWithRestoreEventFailure(t *testing.T, client *testClient) []byte {
	t.Helper()
	db := client.server.application.Store.Database
	if _, err := db.Exec(`CREATE TRIGGER reject_restore_event BEFORE INSERT ON audit_events
		WHEN NEW.kind = 'restore_completed' BEGIN SELECT RAISE(ABORT, 'restore event fault'); END`); err != nil {
		t.Fatal(err)
	}
	archive := client.fetchDownload("/api/v1/backups", map[string]string{"passphrase": backupPassphrase})
	if _, err := db.Exec("DROP TRIGGER reject_restore_event"); err != nil {
		t.Fatal(err)
	}
	if archive.Status != http.StatusOK {
		t.Fatalf("creating rollback fixture: %d %s", archive.Status, archive.Body)
	}
	return archive.Body
}

func TestFailedRestoreRollsBackAndKeepsServing(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	client.createItem(map[string]any{"name": "In the backup"})
	archive := backupWithRestoreEventFailure(t, client)
	client.createItem(map[string]any{"name": "After the backup"})
	id, path := prepareText(t, server.application)

	var swapped atomic.Bool
	swapData = func(data, staging string) (string, error) {
		rollback, err := backup.Swap(data, staging)
		swapped.Store(err == nil)
		return rollback, err
	}
	t.Cleanup(func() { swapData = backup.Swap })
	if result := client.restore(archive, backupPassphrase); !swapped.Load() || result.code() != "restore_rolled_back" {
		t.Fatalf("restore event failure: swapped=%t, response %d %s", swapped.Load(), result.Status, result.Body)
	}
	if err := backup.CheckRecovery(server.application.Configuration.DataDirectory); err != nil {
		t.Fatal(err)
	}
	if itemCount(server, "After the backup") != 1 {
		t.Fatal("the previous data is not back")
	}
	if rollbacks, _ := filepath.Glob(filepath.Join(server.application.Configuration.DataDirectory, "rollback-*")); len(rollbacks) != 0 {
		t.Fatalf("rollback copy kept after a confirmed rollback: %v", rollbacks)
	}
	if result := client.do(http.MethodGet, "/api/v1/items", nil); result.Status != http.StatusOK {
		t.Fatalf("Keeps did not resume after a confirmed rollback: %d", result.Status)
	}
	checkDownloadPath(t, path, true)
	if r := client.do(http.MethodGet, downloadPathPrefix+id, nil); r.Status != http.StatusOK || string(r.Body) != "hello" {
		t.Fatalf("original download lost after rollback, status %d", r.Status)
	}
}

func TestUnconfirmedRollbackKeepsKeepsUnavailable(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	if err := server.application.needRecovery(errors.New("injected")); !errors.Is(err, errRecoveryNeeded) {
		t.Fatal(err)
	}
	if result := client.do(http.MethodGet, "/api/v1/items", nil); result.code() != "recovery_needed" {
		t.Fatalf("requests were served after an unconfirmed rollback: %d %s", result.Status, result.Body)
	}
	server.application.resumeBackground()
	cfg := server.application.Configuration
	if err := server.application.Close(); err != nil {
		t.Fatal(err)
	}
	if app, err := Open(t.Context(), cfg); err == nil {
		app.Close()
		t.Fatal("restart ignored pending manual recovery")
	}
	// The injected failure left the original installation intact. Simulate
	// the documented offline acknowledgement after inspection.
	marker := filepath.Join(cfg.DataDirectory, backup.RecoveryFileName)
	if err := os.Rename(marker, marker+".reviewed"); err != nil {
		t.Fatal(err)
	}
	app, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	app.Close()
}

// A failed last move reverses the earlier ones. The original files must
// actually reopen before the marker and the staged evidence can go away.
func TestBrowserRestoreReversedMoves(t *testing.T) {
	for _, failReopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("failReopen=%t", failReopen), func(t *testing.T) {
			server := newTestServer(t)
			client := server.claimed()
			client.createItem(map[string]any{"name": "original"})
			archive := client.fetchDownload("/api/v1/backups", map[string]string{"passphrase": backupPassphrase})
			app := server.application
			if failReopen {
				if _, err := app.Store.Database.Exec("UPDATE schema_migrations SET version = 999999 WHERE version = 1"); err != nil {
					t.Fatal(err)
				}
			}
			swapData = func(data, staging string) (string, error) {
				if err := os.Remove(filepath.Join(staging, "blobs")); err != nil {
					return "", err
				}
				return backup.Swap(data, staging)
			}
			t.Cleanup(func() { swapData = backup.Swap })
			result := client.restore(archive.Body, backupPassphrase)
			data := app.Configuration.DataDirectory
			pending := backup.CheckRecovery(data)
			if !failReopen {
				if result.code() != "restore_rolled_back" || pending != nil || itemCount(server, "original") != 1 {
					t.Fatalf("checked rollback: %s, %v", result.Body, pending)
				}
				return
			}
			if result.code() != "recovery_needed" || pending == nil {
				t.Fatalf("unconfirmed rollback: %s, %v", result.Body, pending)
			}
			files, err := filepath.Glob(filepath.Join(data, "restore-staging", "*", "keeps.db"))
			if err != nil || len(files) != 1 || !strings.Contains(pending.Error(), filepath.Dir(files[0])) {
				t.Fatalf("staged database was lost or unreported: %v, %v, %v", files, err, pending)
			}
			if restarted, err := Open(t.Context(), app.Configuration); err == nil {
				restarted.Close()
				t.Fatal("reopened after an unconfirmed rollback")
			}
		})
	}
}

func TestRestoreLockExcludesOnlineCommands(t *testing.T) {
	data := t.TempDir()
	online, err := AcquireOnlineLock(data)
	if err != nil {
		t.Fatal(err)
	}
	if unlock, err := AcquireRestoreLock(data); err == nil {
		unlock()
		t.Fatal("restore raced a running online command")
	}
	online()
	restore, err := AcquireRestoreLock(data)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	if unlock, err := AcquireOnlineLock(data); err == nil {
		unlock()
		t.Fatal("online command raced a pending swap")
	}
}

func stageArchive(t *testing.T, application *Application, archive []byte) string {
	t.Helper()
	identity, err := age.NewScryptIdentity(backupPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	staging, _, err := backup.Stage(context.Background(), application.Configuration.DataDirectory, bytes.NewReader(archive), identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(staging) })
	return staging
}

// cancelOnceSwapped cancels the restore's request the moment the live data
// has been moved, like a browser closed in the middle of a restore.
func cancelOnceSwapped(t *testing.T) context.Context {
	t.Helper()
	request, cancel := context.WithCancel(context.Background())
	swapData = func(data string, staging string) (string, error) {
		rollback, err := backup.Swap(data, staging)
		cancel()
		return rollback, err
	}
	t.Cleanup(func() {
		swapData = backup.Swap
		cancel()
	})
	return request
}

func TestARestoreOutlivesTheBrowserThatStartedIt(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	application := server.application
	client.createItem(map[string]any{"name": "In the backup"})
	archive := client.fetchDownload("/api/v1/backups", map[string]string{"passphrase": backupPassphrase}).Body
	fault := backupWithRestoreEventFailure(t, client)
	client.createItem(map[string]any{"name": "After the backup"})
	serving := func(want int) {
		t.Helper()
		if result := client.do(http.MethodGet, "/api/v1/items", nil); result.Status != want {
			t.Fatalf("items answered %d %s, expected %d", result.Status, result.Body, want)
		}
	}

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if err := application.swapIn(gone, stageArchive(t, application, archive)); !errors.Is(err, context.Canceled) {
		t.Fatalf("a request gone before the swap: %v", err)
	}
	if itemCount(server, "After the backup") != 1 {
		t.Fatal("a request gone before the swap still changed the data")
	}
	serving(http.StatusOK)

	err := application.swapIn(cancelOnceSwapped(t), stageArchive(t, application, fault))
	if err == nil || !strings.Contains(err.Error(), "restore event fault") || errors.Is(err, errRecoveryNeeded) {
		t.Fatalf("a failed restore whose browser left was not put back cleanly: %v", err)
	}
	if itemCount(server, "After the backup") != 1 {
		t.Fatal("the previous data is not back")
	}
	serving(http.StatusOK)

	if err := application.swapIn(cancelOnceSwapped(t), stageArchive(t, application, archive)); err != nil {
		t.Fatalf("a restore whose browser left did not finish: %v", err)
	}
	if itemCount(server, "In the backup") != 1 || itemCount(server, "After the backup") != 0 {
		t.Fatal("the backup's data is not in place")
	}
	var sessions int
	application.Store.Database.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions)
	if sessions != 0 {
		t.Fatal("sessions survived the restore")
	}
	serving(http.StatusUnauthorized)
}
