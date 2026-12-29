package items

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/aiulian25/keeps/internal/store"
)

// FileCounts captures the same direct files and shared invoices as loadAttachments.
// Take both snapshots inside the link transaction, once per batch.
type FileCounts map[int64]int

func CountFiles(ctx context.Context, tx *sql.Tx, itemID, purchaseID int64) (FileCounts, error) {
	rows, err := tx.QueryContext(ctx, `SELECT i.id,
		(SELECT count(*) FROM item_attachments WHERE item_id = i.id) +
		(SELECT count(*) FROM purchase_attachments WHERE purchase_id = ?)
		FROM items i WHERE i.id = ? OR i.purchase_id = ?`, purchaseID, itemID, purchaseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := FileCounts{}
	for rows.Next() {
		var id int64
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		counts[id] = count
	}
	return counts, rows.Err()
}

// RecordChanges skips the primary item during a full save. Its creation or
// update already owns that revision. Standalone operations include it.
func (before FileCounts) RecordChanges(ctx context.Context, tx *sql.Tx, itemID, purchaseID int64, fullSave bool) error {
	after, err := CountFiles(ctx, tx, itemID, purchaseID)
	if err != nil {
		return err
	}
	for id, from := range before {
		to := after[id]
		if from == to || (fullSave && id == itemID) {
			continue
		}
		if _, err := tx.ExecContext(ctx, "UPDATE items SET revision = revision + 1, updated_at = ? WHERE id = ?", store.Now(), id); err != nil {
			return err
		}
		change := map[string]string{"from": strconv.Itoa(from), "to": strconv.Itoa(to)}
		if err := recordRevision(ctx, tx, id, sourceUser, map[string]any{"attachments": change}); err != nil {
			return err
		}
	}
	return nil
}
