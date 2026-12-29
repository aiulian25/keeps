package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aiulian25/keeps/internal/auth"
	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/httpapi"
)

const (
	preparedFilePattern      = config.PreparedDownloadPrefix + "*"
	downloadSweepInterval    = time.Minute
	preparedDownloadLifetime = 15 * time.Minute
	downloadIdentifierBytes  = 16
	downloadPathPrefix       = "/api/v1/downloads/"
)

var (
	errNotEnoughSpace = httpapi.NewError(http.StatusInsufficientStorage, "not_enough_space", "There isn't enough free space on the server to prepare this file. Free some space and try again. Nothing was changed.")
	errPrepareFailed  = httpapi.NewError(http.StatusInternalServerError, "prepare_failed", "Keeps couldn't prepare this file. Nothing was changed. Try again; if it keeps failing, check the server logs.")
	errDownloadGone   = httpapi.NewError(http.StatusNotFound, "download_expired", "This download has expired or was already used. Prepare it again.")
)

// preparedDownload is a finished file in the private temporary folder,
// waiting for the browser to fetch it once.
type preparedDownload struct {
	path        string
	filename    string
	contentType string
	userID      int64
	created     time.Time
}

// downloads holds files that were written completely before the browser was
// told they exist, so a failure is reported instead of becoming a partial file.
type downloads struct {
	mutex   sync.Mutex
	entries map[string]preparedDownload
	// Paths stay owned from creation through the end of ServeContent.
	owned map[string]bool
}

// prepare writes the whole file first. On any error the partial file is
// removed and an error the owner can act on is returned.
func (d *downloads) prepare(directory string, userID int64, filename string, contentType string, write func(io.Writer) error) (string, time.Time, error) {
	d.mutex.Lock()
	file, err := os.CreateTemp(directory, preparedFilePattern)
	if err == nil {
		if d.owned == nil {
			d.owned = make(map[string]bool)
		}
		d.owned[file.Name()] = true
	}
	d.mutex.Unlock()
	if err != nil {
		return "", time.Time{}, preparationError(err)
	}
	err = write(file)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		d.release(file.Name())
		return "", time.Time{}, preparationError(err)
	}

	identifier := make([]byte, downloadIdentifierBytes)
	if _, err := rand.Read(identifier); err != nil {
		d.release(file.Name())
		return "", time.Time{}, err
	}
	id := hex.EncodeToString(identifier)
	d.mutex.Lock()
	defer d.mutex.Unlock()
	if d.entries == nil {
		d.entries = map[string]preparedDownload{}
	}
	created := time.Now()
	d.entries[id] = preparedDownload{path: file.Name(), filename: filename, contentType: contentType, userID: userID, created: created}
	return downloadPathPrefix + id, created.Add(preparedDownloadLifetime).UTC(), nil
}

func preparationError(err error) error {
	slog.Error("preparing a download failed", "error", err)
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return errNotEnoughSpace
	}
	var apiError *httpapi.Error
	if errors.As(err, &apiError) {
		return apiError
	}
	return errPrepareFailed
}

// take hands a prepared file to exactly one request.
func (d *downloads) take(id string, userID int64) (preparedDownload, bool) {
	d.mutex.Lock()
	defer d.mutex.Unlock()
	entry, found := d.entries[id]
	if !found || entry.userID != userID || time.Since(entry.created) >= preparedDownloadLifetime {
		return preparedDownload{}, false
	}
	delete(d.entries, id)
	return entry, true
}

// Check the same owner and lifetime without consuming the one-use GET.
// Leave a small margin for the browser to initiate the native request.
func (a *Application) handleDownloadStatus(writer http.ResponseWriter, request *http.Request) error {
	const handoffMargin = 5 * time.Second
	principal := auth.PrincipalFromRequest(request)
	d := &a.downloads
	d.mutex.Lock()
	entry, found := d.entries[request.PathValue("id")]
	d.mutex.Unlock()
	if !found || entry.userID != principal.UserID || time.Since(entry.created)+handoffMargin >= preparedDownloadLifetime {
		return errDownloadGone
	}
	if !auth.ConfirmationValidFor(principal, handoffMargin) {
		return httpapi.ErrReauthenticate
	}
	if _, err := os.Stat(entry.path); err != nil {
		return errDownloadGone
	}
	httpapi.WriteJSON(writer, http.StatusNoContent, nil)
	return nil
}

func (d *downloads) release(path string) {
	d.mutex.Lock()
	defer d.mutex.Unlock()
	d.releaseLocked(path)
}

func (d *downloads) releaseLocked(path string) {
	delete(d.owned, path)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("download cleanup failed, will retry", "error", err)
	}
}

// discardReady runs after a committed restore while requests and workers
// are paused. Numeric owner IDs may refer to a different household now.
func (d *downloads) discardReady() {
	d.mutex.Lock()
	defer d.mutex.Unlock()
	for id, entry := range d.entries {
		delete(d.entries, id)
		d.releaseLocked(entry.path)
	}
}

// Unowned files are leftovers from a previous process or failed removals.
// Download tokens are process-local, so neither can be used after restart.
func (d *downloads) removeExpired(directory string) {
	files, err := os.ReadDir(directory)
	if err != nil {
		slog.Warn("listing prepared downloads failed, will retry", "error", err)
	}
	d.mutex.Lock()
	defer d.mutex.Unlock()
	for _, file := range files {
		if !strings.HasPrefix(file.Name(), config.PreparedDownloadPrefix) || !file.Type().IsRegular() {
			continue
		}
		path := filepath.Join(directory, file.Name())
		if !d.owned[path] {
			d.releaseLocked(path)
		}
	}
	for id, entry := range d.entries {
		if time.Since(entry.created) >= preparedDownloadLifetime {
			delete(d.entries, id)
			d.releaseLocked(entry.path)
		}
	}
}

func (d *downloads) run(ctx context.Context, directory string) {
	ticker := time.NewTicker(downloadSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.removeExpired(directory)
		}
	}
}

func (a *Application) handleDownload(writer http.ResponseWriter, request *http.Request) error {
	entry, found := a.downloads.take(request.PathValue("id"), auth.PrincipalFromRequest(request).UserID)
	if !found {
		return errDownloadGone
	}
	defer a.downloads.release(entry.path)
	file, err := os.Open(entry.path)
	if err != nil {
		return errDownloadGone
	}
	defer file.Close()
	// A large backup can take longer to send than ordinary responses may.
	http.NewResponseController(writer).SetWriteDeadline(time.Now().Add(config.DownloadMaximumDuration))
	attachmentHeaders(writer, entry.contentType, entry.filename)
	http.ServeContent(writer, request, entry.filename, entry.created, file)
	return nil
}

func (a *Application) temporaryDirectory() string {
	return a.Configuration.Directory(config.TempDirectoryName)
}
