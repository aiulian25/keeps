package auth

import (
	"testing"
	"time"

	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/store"
)

func TestSessionInventoryBoundaries(t *testing.T) {
	s, owner := claimedForRace(t)
	ctx := t.Context()
	db := s.store.Database
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	// The current session is exactly at the inclusive idle limit. Store its
	// last activity with an offset to catch comparisons of timestamp strings.
	last := now.Add(-config.SessionIdleTimeout).In(time.FixedZone("fixture", 2*60*60))
	if _, err := db.Exec("UPDATE sessions SET last_seen_at=?,expires_at=? WHERE id=?", last.Format(time.RFC3339Nano), store.FormatTime(now.Add(time.Hour)), owner.SessionID); err != nil {
		t.Fatal(err)
	}
	// A second full session has one nanosecond left until absolute expiry.
	if _, _, err := s.createSession(ctx, db, owner.UserID, false, "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE sessions SET last_seen_at=?,expires_at=? WHERE id<>?", store.FormatTime(now), store.FormatTime(now.Add(time.Nanosecond)), owner.SessionID); err != nil {
		t.Fatal(err)
	}

	active, err := s.listSessionsAt(ctx, owner, now)
	if err != nil || len(active) != 2 {
		t.Fatalf("active=%d err=%v", len(active), err)
	}
	for _, entry := range active {
		if entry.Current != (entry.ID == owner.SessionID) {
			t.Errorf("incorrect current flag for %d", entry.ID)
		}
	}
	expired, err := s.listSessionsAt(ctx, owner, now.Add(time.Nanosecond))
	if err != nil || len(expired) != 0 {
		t.Fatalf("at absolute expiry and just past idle limit: active=%d err=%v", len(expired), err)
	}

	if _, err := db.Exec("UPDATE sessions SET expires_at='unreadable' WHERE id<>?", owner.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.listSessionsAt(ctx, owner, now); err == nil {
		t.Fatal("invalid deadline treated as ordinary expiry")
	}
}
