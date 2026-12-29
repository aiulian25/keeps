package backup

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/aiulian25/keeps/internal/blob"
	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/secrets"
	"github.com/aiulian25/keeps/internal/store"
)

func archiveFixture(t *testing.T) (Sources, *age.X25519Identity) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(t.Context(), filepath.Join(dir, databasePath), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	blobs, err := blob.New(filepath.Join(dir, "blobs"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file, err := blobs.Write(strings.NewReader("original"), 8)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Database.Exec("INSERT INTO households (id,name,created_at) VALUES (1,'Test','now')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Database.Exec(`INSERT INTO attachments (household_id, kind, storage_key, filename, media_type, size_bytes, sha256, created_at)
		VALUES (1, 'document', ?, 'proof.pdf', 'application/pdf', ?, ?, 'now')`, file.Key, file.Size, file.SHA256); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, keyPath)
	if _, err := secrets.LoadOrCreate(key); err != nil {
		t.Fatal(err)
	}
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return Sources{Store: db, Blobs: blobs, KeyFile: key, TemporaryDir: t.TempDir()}, identity
}

// Measure the actual encoded entries independently of the format accounting.
// This includes JSON whitespace, but excludes tar padding and age framing.
func measureArchive(t *testing.T, archive []byte, identity age.Identity) archiveBudget {
	t.Helper()
	plain, err := age.Decrypt(bytes.NewReader(archive), identity)
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(plain)
	var exact archiveBudget
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return exact
		}
		if err != nil {
			t.Fatal(err)
		}
		size, err := io.Copy(io.Discard, reader)
		if err != nil {
			t.Fatal(err)
		}
		exact.entriesLeft++
		exact.bytesLeft += size
		switch header.Name {
		case manifestPath:
			exact.manifestBytes = size
		case keyPath:
			if size != 32 {
				t.Fatalf("instance key size %d", size)
			}
		default:
			if strings.HasPrefix(header.Name, blobPrefix) {
				exact.blobBytes = max(exact.blobBytes, size)
			}
		}
	}
}

func TestArchiveBudgetRoundTrip(t *testing.T) {
	sources, identity := archiveFixture(t)
	// Keep timestamp precision constant across snapshots so the JSON length
	// cannot vary between the measurement and the boundary writes.
	createdAt := store.Now()
	var probe bytes.Buffer
	written, err := newArchiveBudget().write(t.Context(), sources, &probe, createdAt, identity.Recipient())
	if err != nil || !written.Complete() {
		t.Fatalf("initial write: %v", err)
	}
	exact := measureArchive(t, probe.Bytes(), identity)
	if exact.entriesLeft != 4 || exact.blobBytes != 8 || exact.manifestBytes == 0 || exact.bytesLeft >= int64(probe.Len()) {
		t.Fatalf("unexpected test archive: %+v", exact)
	}

	// The same bytes must be accepted at the limit and rejected when just
	// one entry or one byte over. Exercise the writer and both reader paths.
	for _, tc := range []struct {
		name   string
		reduce func(*archiveBudget)
	}{
		{"exact", nil},
		{"one entry over", func(b *archiveBudget) { b.entriesLeft-- }},
		{"total one byte over", func(b *archiveBudget) { b.bytesLeft-- }},
		{"manifest one byte over", func(b *archiveBudget) { b.manifestBytes-- }},
		{"blob one byte over", func(b *archiveBudget) { b.blobBytes-- }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			budget := exact
			var want error
			if tc.reduce != nil {
				tc.reduce(&budget)
				want = ErrArchiveTooLarge
			}
			var dst bytes.Buffer
			got, err := budget.write(t.Context(), sources, &dst, createdAt, identity.Recipient())
			if !errors.Is(err, want) {
				t.Errorf("write: %v, want %v", err, want)
			}
			archive := probe.Bytes()
			if want == nil {
				if !reflect.DeepEqual(got, written) {
					t.Fatal("exact-limit write changed the manifest")
				}
				archive = dst.Bytes()
			}
			scratch, data := t.TempDir(), t.TempDir()
			verified, err := budget.verify(t.Context(), bytes.NewReader(archive), identity, scratch)
			if !errors.Is(err, want) || (want == nil && !reflect.DeepEqual(verified, written)) {
				t.Errorf("verify: %v, want %v and matching manifest", err, want)
			}
			if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
				t.Errorf("verification leftovers: %v, %v", entries, err)
			}
			stage, staged, err := budget.stage(t.Context(), data, bytes.NewReader(archive), identity)
			if !errors.Is(err, want) || (want == nil && !reflect.DeepEqual(staged, written)) {
				t.Errorf("stage: %v, want %v and matching manifest", err, want)
			}
			if want != nil {
				entries, err := os.ReadDir(filepath.Join(data, config.StagingDirectoryName))
				if stage != "" || err != nil || len(entries) != 0 {
					t.Fatalf("rejected staging left %q, %v, %v", stage, entries, err)
				}
			} else if data, err := os.ReadFile(filepath.Join(stage, written.Files[2].Path)); err != nil || string(data) != "original" {
				t.Fatalf("staged document: %q, %v", data, err)
			}
		})
	}
}

func TestArchiveBudgetRejectsInvalidSources(t *testing.T) {
	sources, identity := archiveFixture(t)
	for _, size := range []int64{31, 33} {
		if err := os.Truncate(sources.KeyFile, size); err != nil {
			t.Fatal(err)
		}
		if _, err := Write(t.Context(), sources, io.Discard, identity.Recipient()); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("write with %d-byte key: %v", size, err)
		}
	}
	if err := os.Truncate(sources.KeyFile, 32); err != nil {
		t.Fatal(err)
	}
	if _, err := sources.Store.Database.Exec("UPDATE schema_migrations SET version = ? WHERE version = 1", store.LatestSchemaVersion()+1); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(t.Context(), sources, io.Discard, identity.Recipient()); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("wrote a snapshot with a newer schema: %v", err)
	}
}

func TestArchiveRejectsFailedSnapshotIntegrityCheck(t *testing.T) {
	sources, identity := archiveFixture(t)
	// In the disposable database only, simulate a damaged row by declaring
	// an existing NULL invalid. Manifest queries still work on this snapshot.
	if _, err := sources.Store.Database.Exec(`CREATE TABLE fixture (n INTEGER);
		INSERT INTO fixture VALUES (NULL);
		PRAGMA writable_schema = ON;
		UPDATE sqlite_schema SET sql = 'CREATE TABLE fixture (n INTEGER NOT NULL)' WHERE name = 'fixture';
		PRAGMA writable_schema = RESET;`); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(t.Context(), sources, io.Discard, identity.Recipient()); !errors.Is(err, ErrDamaged) {
		t.Fatalf("backup with a failed integrity check: %v", err)
	}
}

func TestArchiveBudgetTotalCannotWrap(t *testing.T) {
	budget := newArchiveBudget()
	if err := budget.consume(keyPath, 32); err != nil {
		t.Fatal(err)
	}
	if err := budget.consume(databasePath, math.MaxInt64); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("oversized database bypassed total: %v", err)
	}
}
