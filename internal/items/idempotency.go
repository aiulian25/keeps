package items

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/aiulian25/keeps/internal/httpapi"
	"github.com/aiulian25/keeps/internal/store"
)

const (
	IdempotencyHeader    = "Idempotency-Key"
	manualSave           = "manual"
	legacyManualKeyBytes = 100
)

var errSaveGone = httpapi.NewError(http.StatusGone, "idempotency_result_gone", "The original save can no longer be verified. Check your items before starting a new save.")

// ImportSave claims the reviewed draft inside the item transaction. Only a
// first submission needs the draft. A retry can arrive long after cleanup.
type ImportSave struct {
	ID    string
	Claim func(*sql.Tx) (*ImportOrigin, error)
}

type saveKey struct {
	householdID, userID int64
	operation, key      string
}

func (k saveKey) previousResult(ctx context.Context, tx *sql.Tx) (int64, bool, error) {
	if k.key == "" {
		return 0, false, nil
	}
	// The old manual endpoint stored only the first 100 bytes. Match those
	// reservations as well as exact legacy keys, never truncate new keys.
	legacyKey := k.key
	if k.operation == manualSave && len(legacyKey) > legacyManualKeyBytes {
		legacyKey = legacyKey[:legacyManualKeyBytes]
	}
	var target sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT resource_id FROM idempotency_keys
		WHERE household_id = ?1 AND user_id = ?2 AND operation = 'legacy' AND idempotency_key IN (?3, ?4)
		UNION ALL
		SELECT resource_id FROM idempotency_keys
		WHERE household_id = ?1 AND user_id = ?2 AND operation = ?5 AND idempotency_key = ?3`,
		k.householdID, k.userID, k.key, legacyKey, k.operation).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !target.Valid {
		return 0, false, errSaveGone
	}
	return target.Int64, true, nil
}

func (k saveKey) remember(ctx context.Context, tx *sql.Tx, itemID int64) error {
	if k.key == "" {
		return nil
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO idempotency_keys
		(household_id, user_id, operation, idempotency_key, resource_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, k.householdID, k.userID, k.operation, k.key, itemID, store.Now())
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errors.New("save did not record its idempotency key")
	}
	return nil
}
