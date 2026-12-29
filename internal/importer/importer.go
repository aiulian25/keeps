// Package importer turns a public product link into an editable draft. It
// never saves an item by itself: the user reviews the draft first.
package importer

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/aiulian25/keeps/internal/attachments"
	"github.com/aiulian25/keeps/internal/blob"
	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/httpapi"
	"github.com/aiulian25/keeps/internal/importer/extract"
	"github.com/aiulian25/keeps/internal/items"
	"github.com/aiulian25/keeps/internal/money"
	"github.com/aiulian25/keeps/internal/safefetch"
	"github.com/aiulian25/keeps/internal/store"
)

const (
	StateQueued    = "queued"
	StateRunning   = "running"
	StateDone      = "done"
	StateFailed    = "failed"
	StateCancelled = "cancelled"
	StateSaved     = "saved"

	codeNoDetails  = "no_details"
	codeTimeout    = string(safefetch.CodeTimeout)
	pageAccept     = "text/html,application/xhtml+xml;q=0.9,*/*;q=0.5"
	imageAccept    = "image/jpeg,image/png,image/webp;q=0.9"
	identifierSize = 16
	imageFilename  = "product-photo"
)

// Fetcher is the safe outbound fetcher (an interface so tests can serve
// fixtures without network access).
type Fetcher interface {
	Get(ctx context.Context, rawURL string, limits safefetch.Limits, acceptHeader string) (*safefetch.Response, error)
}

type Service struct {
	store       *store.Store
	fetcher     Fetcher
	attachments *attachments.Service
	items       *items.Service
	wake        chan struct{}
	mutex       sync.Mutex
	cancels     map[string]context.CancelFunc
}

func NewService(database *store.Store, fetcher Fetcher, attachmentService *attachments.Service, itemService *items.Service) *Service {
	return &Service{store: database, fetcher: fetcher, attachments: attachmentService, items: itemService,
		wake: make(chan struct{}, 1), cancels: map[string]context.CancelFunc{}}
}

type Candidate struct {
	// One-based within this draft. Alternatives share product fields and photos.
	ProductNumber int          `json:"productNumber,omitempty"`
	Name          string       `json:"name"`
	Description   string       `json:"description"`
	Brand         string       `json:"brand"`
	Model         string       `json:"model"`
	SKU           string       `json:"sku"`
	ListingPrice  *items.Money `json:"listingPrice"`
	Availability  string       `json:"availability"`
	Seller        string       `json:"seller"`
	ImageIDs      []int64      `json:"imageIds"`
}

type Result struct {
	Candidates []Candidate       `json:"candidates"`
	PageTitle  string            `json:"pageTitle"`
	Partial    bool              `json:"partial"`
	Sources    map[string]string `json:"sources"`
}

type Draft struct {
	ID          string                   `json:"id"`
	State       string                   `json:"state"`
	ErrorCode   string                   `json:"errorCode,omitempty"`
	SourceURL   string                   `json:"sourceUrl"`
	SourceHost  string                   `json:"sourceHost"`
	RetrievedAt string                   `json:"retrievedAt,omitempty"`
	Images      []attachments.Attachment `json:"images,omitempty"`
	Result
}

func newIdentifier() (string, error) {
	random := make([]byte, identifierSize)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return hex.EncodeToString(random), nil
}

func fetchErrorCode(err error) string {
	var fetchError *safefetch.Error
	if errors.As(err, &fetchError) {
		return string(fetchError.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return codeTimeout
	}
	return string(safefetch.CodeFetchFailed)
}

// Start validates the link immediately (so obviously unusable links fail
// without a job) and queues the import.
func (s *Service) Start(ctx context.Context, householdID int64, userID int64, rawURL string) (Draft, error) {
	normalised, err := safefetch.NormaliseURL(rawURL)
	if err != nil {
		code := fetchErrorCode(err)
		return Draft{}, &httpapi.Error{Status: http.StatusBadRequest, Code: code, Message: "This link can't be used.", Fields: map[string]string{"url": code}}
	}
	identifier, err := newIdentifier()
	if err != nil {
		return Draft{}, err
	}
	now := time.Now()
	_, err = s.store.Database.ExecContext(ctx, `INSERT INTO imports (id, household_id, user_id, source_url, state, expires_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		identifier, householdID, userID, normalised.String(), StateQueued, store.FormatTime(now.Add(config.ImportDraftLifetime)), store.FormatTime(now), store.FormatTime(now))
	if err != nil {
		return Draft{}, err
	}
	s.signal()
	return Draft{ID: identifier, State: StateQueued, SourceURL: normalised.String(), SourceHost: normalised.Hostname()}, nil
}

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) Get(ctx context.Context, householdID int64, identifier string) (Draft, error) {
	draft, err := readDraft(s.store.Database.QueryRowContext(ctx, draftQuery, identifier, householdID))
	if err != nil || len(draft.Candidates) == 0 {
		return draft, err
	}

	// The stored candidates only contain numbers. Resolve each photo once
	// through its live draft link, since an unlinked ID can be reused.
	rows, err := s.store.Database.QueryContext(ctx, `SELECT a.id, a.kind, a.filename, a.media_type, a.size_bytes,
			a.preview_key IS NOT NULL, a.created_at, a.storage_key
		FROM import_images i JOIN attachments a ON a.id = i.attachment_id
		WHERE i.import_id = ? AND a.household_id = ? AND a.kind = 'photo' ORDER BY i.position`, identifier, householdID)
	if err != nil {
		return Draft{}, err
	}
	defer rows.Close()
	linked := make(map[int64]bool)
	for rows.Next() {
		var image attachments.Attachment
		var key string
		if err := rows.Scan(&image.ID, &image.Kind, &image.Filename, &image.MediaType, &image.SizeBytes,
			&image.HasPreview, &image.CreatedAt, &key); err != nil {
			return Draft{}, err
		}
		image.Token = blob.AttachmentToken(key)
		draft.Images = append(draft.Images, image)
		linked[image.ID] = true
	}
	if err := rows.Err(); err != nil {
		return Draft{}, err
	}
	for index, candidate := range draft.Candidates {
		draft.Candidates[index].ImageIDs = savedImages(candidate.ImageIDs, linked)
	}
	return draft, nil
}

const draftQuery = `SELECT id, state, error_code, source_url, result_json, retrieved_at FROM imports WHERE id = ? AND household_id = ?`

func readDraft(row *sql.Row) (Draft, error) {
	var draft Draft
	var resultJSON string
	var retrieved sql.NullString
	err := row.Scan(&draft.ID, &draft.State, &draft.ErrorCode, &draft.SourceURL, &resultJSON, &retrieved)
	if errors.Is(err, sql.ErrNoRows) {
		return Draft{}, httpapi.ErrNotFound
	}
	if err != nil {
		return Draft{}, err
	}
	draft.RetrievedAt = retrieved.String
	if parsed, parseErr := url.Parse(draft.SourceURL); parseErr == nil {
		draft.SourceHost = parsed.Hostname()
	}
	if resultJSON != "" {
		json.Unmarshal([]byte(resultJSON), &draft.Result)
	}
	if draft.Candidates == nil {
		draft.Candidates = []Candidate{}
	}
	return draft, nil
}

// Keep the candidate's photo order, dropping missing links and the 0 IDs
// that drafts made by earlier versions could hold for failed downloads.
func savedImages(identifiers []int64, linked map[int64]bool) []int64 {
	saved := []int64{}
	for _, identifier := range identifiers {
		if identifier != 0 && linked[identifier] {
			saved = append(saved, identifier)
		}
	}
	return saved
}

func (s *Service) Cancel(ctx context.Context, householdID int64, identifier string) error {
	result, err := s.store.Database.ExecContext(ctx, `UPDATE imports SET state = ?, lease_expires_at = NULL, updated_at = ? WHERE id = ? AND household_id = ? AND state IN (?, ?)`,
		StateCancelled, store.Now(), identifier, householdID, StateQueued, StateRunning)
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed == 0 {
		_, err := s.Get(ctx, householdID, identifier)
		return err
	}
	s.mutex.Lock()
	if cancel, running := s.cancels[identifier]; running {
		cancel()
	}
	s.mutex.Unlock()
	return nil
}

// Save creates the item from the reviewed values. Imported values are kept
// as listing data; the price paid and purchase date come only from the user.
func (s *Service) Save(ctx context.Context, householdID int64, userID int64, identifier string, candidateIndex int, input items.Input, idempotencyKey string) (items.Item, error) {
	claim := func(tx *sql.Tx) (*items.ImportOrigin, error) {
		draft, err := readDraft(tx.QueryRowContext(ctx, draftQuery, identifier, householdID))
		if err != nil {
			return nil, err
		}
		if draft.State == StateSaved {
			return nil, httpapi.NewError(http.StatusConflict, "import_already_saved", "This draft was already saved. Check your items.")
		}
		result, err := tx.ExecContext(ctx, `UPDATE imports SET state = ?, lease_expires_at = NULL, updated_at = ? WHERE id = ? AND household_id = ? AND state = ?`,
			StateSaved, store.Now(), identifier, householdID, draft.State)
		if err != nil {
			return nil, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return nil, err
		} else if n != 1 {
			return nil, errors.New("save did not complete the import draft")
		}
		return importOrigin(draft, candidateIndex), nil
	}
	return s.items.Create(ctx, householdID, userID, idempotencyKey, input, &items.ImportSave{ID: identifier, Claim: claim})
}

func importOrigin(draft Draft, candidateIndex int) *items.ImportOrigin {
	origin := &items.ImportOrigin{SourceURL: draft.SourceURL, SourceHost: draft.SourceHost, RetrievedAt: draft.RetrievedAt, ExtractorVersion: extract.Version, ImportedValues: map[string]string{}}
	hasCandidate := candidateIndex >= 0 && candidateIndex < len(draft.Candidates)
	if hasCandidate {
		candidate := draft.Candidates[candidateIndex]
		origin.Title = candidate.Name
		origin.ImportedValues = map[string]string{
			"name": candidate.Name, "description": candidate.Description,
			"brand": candidate.Brand, "model": candidate.Model, "seller": candidate.Seller,
		}
		if candidate.ListingPrice != nil {
			minor, parseErr := money.ParseDecimal(candidate.ListingPrice.Amount, candidate.ListingPrice.Currency)
			if parseErr == nil {
				origin.ListingPrice = &minor
				origin.ListingCurrency = candidate.ListingPrice.Currency
			}
		}
	}
	if origin.RetrievedAt == "" {
		origin.RetrievedAt = store.Now()
	}
	return origin
}

// RunBackground is the single bounded import worker.
func (s *Service) RunBackground(ctx context.Context) {
	s.recoverInterrupted(ctx)
	ticker := time.NewTicker(config.ImportWorkerPollInterval)
	defer ticker.Stop()
	for {
		for s.processNext(ctx) {
		}
		s.removeExpired(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
		}
	}
}

// At startup the previous worker has stopped, even if its lease is still valid.
func (s *Service) recoverInterrupted(ctx context.Context) {
	if err := s.recoverJobs(ctx, true); err != nil && ctx.Err() == nil {
		slog.Warn("import startup recovery failed", "error", err)
	}
}

// Retire expired attempts before claiming new work. Only drop the draft links
// of rows we actually transitioned. Normal cleanup handles unreferenced files.
func (s *Service) recoverJobs(ctx context.Context, startup bool) error {
	return s.store.Transaction(ctx, func(tx *sql.Tx) error {
		// FormatTime writes UTC RFC3339Nano. Remove the final Z so a whole
		// second sorts before its fractional seconds, including at expiry.
		now := store.Now()
		rows, err := tx.QueryContext(ctx, `UPDATE imports SET state = CASE WHEN attempts >= ? THEN ? ELSE ? END,
			error_code = CASE WHEN attempts >= ? THEN ? ELSE '' END, lease_expires_at = NULL, updated_at = ?
			WHERE (state = ? AND (? OR lease_expires_at IS NULL OR rtrim(lease_expires_at, 'Z') <= rtrim(?, 'Z')))
				OR (state = ? AND attempts >= ?) RETURNING id`,
			config.ImportMaximumAttempts, StateFailed, StateQueued, config.ImportMaximumAttempts, codeTimeout, now,
			StateRunning, startup, now, StateQueued, config.ImportMaximumAttempts)
		if err != nil {
			return err
		}
		defer rows.Close()
		var recovered []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			recovered = append(recovered, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range recovered {
			if _, err := tx.ExecContext(ctx, "DELETE FROM import_images WHERE import_id = ?", id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) removeExpired(ctx context.Context) {
	_, err := s.store.Database.ExecContext(ctx, `DELETE FROM imports WHERE expires_at < ? OR (state IN (?, ?) AND updated_at < ?)`,
		store.Now(), StateSaved, StateCancelled, store.FormatTime(time.Now().Add(-config.ImportLeaseDuration)))
	if err != nil && ctx.Err() == nil {
		slog.Warn("import cleanup failed", "error", err)
	}
}

// The attempt number distinguishes successive owners of the same draft.
type importJob struct {
	id               string
	attempt          int
	householdID      int64
	sourceURL        string
	providedDocument string
}

func (s *Service) processNext(ctx context.Context) bool {
	// Check before every claim, including while the queue stays busy.
	if err := s.recoverJobs(ctx, false); err != nil && ctx.Err() == nil {
		// Recovery rolled back. Other queued work can still proceed.
		slog.Warn("import lease recovery failed", "error", err)
	}
	var job importJob
	err := s.store.Database.QueryRowContext(ctx, `UPDATE imports SET state = ?, attempts = attempts + 1, lease_expires_at = ?, updated_at = ?
		WHERE id = (SELECT id FROM imports WHERE state = ? AND attempts < ? ORDER BY created_at LIMIT 1)
		RETURNING id, source_url, household_id, provided_document, attempts`,
		StateRunning, store.FormatTime(time.Now().Add(config.ImportLeaseDuration)), store.Now(), StateQueued, config.ImportMaximumAttempts).
		Scan(&job.id, &job.sourceURL, &job.householdID, &job.providedDocument, &job.attempt)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
			slog.Warn("import claim failed", "error", err)
		}
		return false
	}

	jobContext, cancel := context.WithTimeout(ctx, config.ImportTotalBudget)
	s.mutex.Lock()
	s.cancels[job.id] = cancel
	s.mutex.Unlock()
	defer func() {
		cancel()
		s.mutex.Lock()
		delete(s.cancels, job.id)
		s.mutex.Unlock()
	}()

	result, errorCode := s.run(jobContext, job)
	s.publishResult(ctx, job, result, errorCode)
	return true
}

// Retry just the database write, without fetching the page or images again.
// Use the worker context so even a timed-out fetch can publish its failure.
// On persistent errors the lease lets a later poll recover this attempt.
func (s *Service) publishResult(ctx context.Context, job importJob, result Result, errorCode string) {
	state := StateDone
	if errorCode != "" {
		state = StateFailed
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		slog.Error("import result encoding failed", "id", job.id, "error", err)
		return
	}
	retrieved := store.Now()
	for write := 1; write <= config.ImportResultWriteAttempts; write++ {
		if write > 1 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(config.ImportWorkerPollInterval):
			}
		}
		// A cancellation, save or newer claim takes precedence over a late result.
		var published string
		err = s.store.Database.QueryRowContext(ctx, `UPDATE imports SET state = ?, error_code = ?, result_json = ?,
			retrieved_at = ?, updated_at = ?, lease_expires_at = NULL WHERE id = ? AND state = ? AND attempts = ? RETURNING id`,
			state, errorCode, string(encoded), retrieved, store.Now(), job.id, StateRunning, job.attempt).Scan(&published)
		if errors.Is(err, sql.ErrNoRows) {
			// Distinguish an ignored write from a claim we no longer own.
			var owned bool
			err = s.store.Database.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM imports WHERE id = ? AND state = ? AND attempts = ?)`,
				job.id, StateRunning, job.attempt).Scan(&owned)
			if err == nil && owned {
				err = errors.New("import result update affected no rows")
			}
		}
		if err == nil || ctx.Err() != nil {
			return
		}
		slog.Warn("import result write failed", "id", job.id, "attempt", job.attempt, "write", write, "error", err)
	}
}

func (s *Service) run(ctx context.Context, job importJob) (Result, string) {
	pageURL, document, errorCode := s.pageContent(ctx, job.sourceURL, job.providedDocument)
	if errorCode != "" {
		return Result{}, errorCode
	}
	extracted, err := extract.Extract(pageURL, document)
	if err != nil {
		return Result{}, codeNoDetails
	}
	result := Result{PageTitle: extracted.PageTitle, Partial: extracted.Partial, Sources: extracted.Sources, Candidates: []Candidate{}}
	for index, product := range extracted.Candidates {
		result.Candidates = append(result.Candidates, Candidate{
			ProductNumber: index + 1, Name: product.Name, Description: product.Description,
			Brand: product.Brand, Model: product.Model, SKU: product.SKU, ImageIDs: []int64{},
		})
	}
	if len(result.Candidates) == 0 && extracted.PageTitle == "" {
		return result, codeNoDetails
	}
	if len(result.Candidates) == 0 {
		result.Candidates = []Candidate{{Name: extracted.PageTitle, ImageIDs: []int64{}}}
		result.Partial = true
	}
	s.downloadImages(ctx, job, extracted, result.Candidates)
	// Expand only after matching each product with its own downloaded photos.
	// Keep the initial product indices stable, then append alternative offers.
	for index, product := range extracted.Candidates {
		if len(product.Offers) == 0 {
			continue
		}
		base := result.Candidates[index]
		primary := 0
		for i, offer := range product.Offers {
			if offer.Price != nil {
				primary = i
				break
			}
		}
		result.Candidates[index] = withOffer(base, product.Offers[primary])
		for i, offer := range product.Offers {
			if i != primary {
				result.Candidates = append(result.Candidates, withOffer(base, offer))
			}
		}
	}
	return result, ""
}

// pageContent returns the page to extract from: the snapshot sent by the
// browser button when there is one, otherwise the page fetched safely.
func (s *Service) pageContent(ctx context.Context, sourceURL string, providedDocument string) (*url.URL, []byte, string) {
	if providedDocument != "" {
		parsed, err := url.Parse(sourceURL)
		if err != nil {
			return nil, nil, codeNoDetails
		}
		return parsed, []byte(providedDocument), ""
	}
	if allowed, err := s.robotsAllow(ctx, sourceURL); err == nil && !allowed {
		return nil, nil, string(safefetch.CodeBlocked)
	}
	page, err := s.fetcher.Get(ctx, sourceURL, safefetch.DefaultPageLimits(), pageAccept)
	if err != nil {
		return nil, nil, fetchErrorCode(err)
	}
	return page.FinalURL, page.Body, ""
}

// Copy a single offer, including its unknowns. Never fill gaps from a sibling.
func withOffer(product Candidate, offer extract.Offer) Candidate {
	product.Availability = offer.Availability
	product.Seller = offer.Seller
	if offer.Price != nil {
		product.ListingPrice = &items.Money{Amount: money.FormatDecimal(offer.Price.MinorUnits, offer.Price.Currency), Currency: offer.Price.Currency}
	}
	return product
}

// downloadImages fetches up to the configured number of distinct candidate
// images through the same safe fetcher. Failures are skipped quietly: the
// draft is still useful without photos. Every attempt counts towards the
// limit, but only images that were saved and linked to the draft are shared
// with the variants that use the same URL.
func (s *Service) downloadImages(ctx context.Context, job importJob, extracted extract.Result, candidates []Candidate) {
	attempted := map[string]bool{}
	saved := map[string]int64{}
	for index, candidate := range extracted.Candidates {
		for _, imageURL := range candidate.ImageURLs {
			if attempted[imageURL] {
				if attachmentID, ok := saved[imageURL]; ok {
					candidates[index].ImageIDs = append(candidates[index].ImageIDs, attachmentID)
				}
				continue
			}
			if len(attempted) >= config.ImportImageCandidates || ctx.Err() != nil {
				return
			}
			attachmentID, err := s.downloadImage(ctx, job, imageURL, len(attempted))
			attempted[imageURL] = true
			if err != nil || attachmentID == 0 {
				continue
			}
			saved[imageURL] = attachmentID
			candidates[index].ImageIDs = append(candidates[index].ImageIDs, attachmentID)
		}
	}
}

var imageTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true}

func (s *Service) downloadImage(ctx context.Context, job importJob, imageURL string, position int) (int64, error) {
	response, err := s.fetcher.Get(ctx, imageURL, safefetch.DefaultImageLimits(), imageAccept)
	if err != nil {
		return 0, err
	}
	sniffed := http.DetectContentType(response.Body)
	if !imageTypes[sniffed] {
		return 0, errors.New("not an image")
	}
	name := path.Base(response.FinalURL.Path)
	if name == "." || name == "/" || !strings.Contains(name, ".") {
		name = imageFilename
	}
	attachment, err := s.attachments.Save(ctx, job.householdID, attachments.KindPhoto, attachments.CleanFilename(name), sniffed, bytes.NewReader(response.Body))
	if err != nil {
		return 0, err
	}
	var linked int64
	err = s.store.Database.QueryRowContext(ctx, `INSERT INTO import_images (import_id, attachment_id, position)
		SELECT id, ?, ? FROM imports WHERE id = ? AND state = ? AND attempts = ? RETURNING attachment_id`,
		attachment.ID, position, job.id, StateRunning, job.attempt).Scan(&linked)
	return linked, err
}
