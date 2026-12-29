package backup

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/aiulian25/keeps/internal/config"
)

type failingExtractionFile struct {
	writeErr, syncErr, closeErr error
	short                       bool
	closes                      int
}

func (f *failingExtractionFile) Write(data []byte) (int, error) {
	if f.short || f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(data), nil
}

func (f *failingExtractionFile) Sync() error { return f.syncErr }

func (f *failingExtractionFile) Close() error {
	f.closes++
	return f.closeErr
}

func TestExtractionDestinationFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		file failingExtractionFile
		want error
	}{
		{"write", failingExtractionFile{writeErr: syscall.ENOSPC}, syscall.ENOSPC},
		{"short write", failingExtractionFile{short: true}, io.ErrShortWrite},
		{"sync", failingExtractionFile{syncErr: syscall.EDQUOT}, syscall.EDQUOT},
		{"close", failingExtractionFile{closeErr: syscall.ENOSPC}, syscall.ENOSPC},
		{"write and close", failingExtractionFile{writeErr: syscall.ENOSPC, closeErr: syscall.EIO}, syscall.ENOSPC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := copyEntryData(strings.NewReader("db"), &tar.Header{Name: databasePath, Size: 2}, &tc.file)
			if !errors.Is(err, ErrDestination) || !errors.Is(err, tc.want) || errors.Is(err, ErrDamaged) || tc.file.closes != 1 {
				t.Fatalf("extraction returned %v after %d closes", err, tc.file.closes)
			}
			if tc.file.closeErr != nil && !errors.Is(err, tc.file.closeErr) {
				t.Fatalf("lost close failure: %v", err)
			}
		})
	}
}

func TestVerificationAndRestoreUseSeparateStorage(t *testing.T) {
	sources, identity := archiveFixture(t)
	var archive bytes.Buffer
	if _, err := Write(t.Context(), sources, &archive, identity.Recipient()); err != nil {
		t.Fatal(err)
	}
	data, scratch := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", scratch)
	if _, err := Verify(t.Context(), bytes.NewReader(archive.Bytes()), identity, scratch); err != nil {
		t.Fatal(err)
	}
	// A failed verification after extraction began must also clean up.
	truncated := archive.Bytes()[:archive.Len()/2]
	if _, err := Verify(t.Context(), bytes.NewReader(truncated), identity, scratch); !errors.Is(err, ErrDamaged) {
		t.Fatalf("truncated input: %v", err)
	}
	stage, _, err := Stage(t.Context(), data, bytes.NewReader(archive.Bytes()), identity)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(stage) != filepath.Join(data, config.StagingDirectoryName) {
		t.Fatalf("unexpected staging location: %s", stage)
	}
	if _, err := os.Stat(filepath.Join(stage, keyPath)); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 {
		t.Fatalf("verification scratch contains %v, %v", files, err)
	}
}
