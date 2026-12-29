package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/secrets"
	"github.com/aiulian25/keeps/internal/store"
	"github.com/go-webauthn/webauthn/webauthn"
)

func newAdmissionService(t *testing.T) *Service {
	t.Helper()
	directory := t.TempDir()
	database, err := store.Open(context.Background(), filepath.Join(directory, "keeps.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	keys, err := secrets.LoadOrCreate(filepath.Join(directory, "instance.key"))
	if err != nil {
		t.Fatal(err)
	}
	origin, _ := url.Parse("http://localhost")
	service, err := NewService(database, config.Configuration{Origin: origin, DevelopmentLoopback: true, DataDirectory: directory}, keys)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func TestAlreadyClaimedSetupDoesNoHashing(t *testing.T) {
	service := newAdmissionService(t)
	service.store.Database.Exec(`UPDATE bootstrap_state SET claimed = 1 WHERE id = 1`)
	for range cap(service.hashSlots) {
		service.hashSlots <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, _, err := service.Claim(ctx, ClaimRequest{SetupCode: "x", HouseholdName: "Home", Username: "alex", Password: "a long enough password", ClientAddress: "198.51.100.1"})
	if !errors.Is(err, ErrAlreadyClaimed) {
		t.Fatalf("a claimed instance waited for password hashing: %v", err)
	}
}

func TestAnonymousPasskeyStartsAreBounded(t *testing.T) {
	service := newAdmissionService(t)
	ctx := context.Background()
	var limited *ErrRateLimited
	started := 0
	for range 20 {
		if _, err := service.BeginPasskeyLogin(ctx, "198.51.100.2"); err != nil {
			if !errors.As(err, &limited) {
				t.Fatal(err)
			}
			break
		}
		started++
	}
	if started == 0 || started > config.LoginFailuresBeforeDelay+1 {
		t.Fatalf("one client started %d passkey sign-ins before being slowed", started)
	}

	future := store.FormatTime(time.Now().Add(time.Minute))
	for index := range config.PasskeyLoginChallengesMaximum {
		service.store.Database.Exec(`INSERT INTO webauthn_challenges (id, user_id, ceremony, session_json, expires_at) VALUES (?, NULL, ?, '{}', ?)`,
			"filler-"+string(rune('a'+index%26))+time.Now().Format("150405.000000000")+string(rune(index)), ceremonyLogin, future)
	}
	if _, err := service.BeginPasskeyLogin(ctx, "198.51.100.3"); !errors.As(err, &limited) {
		t.Fatalf("the cap of unanswered challenges was not enforced: %v", err)
	}
	service.store.Database.Exec(`UPDATE webauthn_challenges SET expires_at = ?`, store.FormatTime(time.Now().Add(-time.Minute)))
	if _, err := service.BeginPasskeyLogin(ctx, "198.51.100.3"); err != nil {
		t.Fatalf("expired challenges did not release capacity: %v", err)
	}
}

// fillChallenges stores count unexpired anonymous sign-in challenges.
func fillChallenges(t *testing.T, service *Service, count int) {
	t.Helper()
	future := store.FormatTime(time.Now().Add(time.Minute))
	for index := range count {
		if _, err := service.store.Database.Exec(`INSERT INTO webauthn_challenges (id, user_id, ceremony, session_json, expires_at) VALUES (?, NULL, ?, '{}', ?)`,
			fmt.Sprintf("filler-%d", index), ceremonyLogin, future); err != nil {
			t.Fatal(err)
		}
	}
}

func anonymousChallengeCount(service *Service) int {
	var count int
	service.store.Database.QueryRow(`SELECT count(*) FROM webauthn_challenges WHERE user_id IS NULL`).Scan(&count)
	return count
}

func TestTheLastChallengePlaceIsGivenOnce(t *testing.T) {
	service, principal := claimedForRace(t)
	ctx := context.Background()
	fillChallenges(t, service, config.PasskeyLoginChallengesMaximum-1)

	// Both starts pass the early check before either stores its challenge.
	for range 2 {
		if err := service.admitLoginChallenge(ctx); err != nil {
			t.Fatalf("a start was refused with a place left: %v", err)
		}
	}
	var limited *ErrRateLimited
	if _, err := service.storeChallenge(ctx, 0, ceremonyLogin, &webauthn.SessionData{}); err != nil {
		t.Fatalf("the first start did not get the last place: %v", err)
	}
	if _, err := service.storeChallenge(ctx, 0, ceremonyLogin, &webauthn.SessionData{}); !errors.As(err, &limited) {
		t.Fatalf("the second start was not refused: %v", err)
	}
	if count := anonymousChallengeCount(service); count != config.PasskeyLoginChallengesMaximum {
		t.Fatalf("%d anonymous challenges are kept, more than the cap", count)
	}

	if _, err := service.storeChallenge(ctx, principal.UserID, ceremonyRegistration, &webauthn.SessionData{}); err != nil {
		t.Fatalf("a signed-in registration was refused by the anonymous cap: %v", err)
	}
	service.store.Database.Exec(`UPDATE webauthn_challenges SET expires_at = ? WHERE id = 'filler-0'`, store.FormatTime(time.Now().Add(-time.Minute)))
	if _, err := service.BeginPasskeyLogin(ctx, "198.51.100.20"); err != nil {
		t.Fatalf("an expired challenge did not free its place: %v", err)
	}
}

// Queue both operations before releasing the only connection. Separate
// reads and writes would hand the connection to the other reader first.
func TestConcurrentFailureAccounting(t *testing.T) {
	s := newAdmissionService(t)
	db := s.store.Database
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := db.Stats().WaitCount
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- s.recordFailure(ctx, "user:a", "client:b") }()
	}
	for db.Stats().WaitCount < start+2 {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for _, subject := range []string{"user:a", "client:b"} {
		var n int
		if err := db.QueryRow("SELECT failures FROM login_failures WHERE subject=?", subject).Scan(&n); err != nil || n != 2 {
			t.Errorf("%s count=%d, want 2, err=%v", subject, n, err)
		}
	}
}

func TestFailureWindowAndProgression(t *testing.T) {
	s := newAdmissionService(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := func(want int, delay time.Duration) {
		t.Helper()
		if err := s.store.Transaction(ctx, func(tx *sql.Tx) error { return recordFailuresAt(ctx, tx, now, "user:a") }); err != nil {
			t.Fatal(err)
		}
		var count int
		var until string
		if err := s.store.Database.QueryRow("SELECT failures, blocked_until FROM login_failures WHERE subject='user:a'").Scan(&count, &until); err != nil {
			t.Fatal(err)
		}
		if count != want || until != store.FormatTime(now.Add(delay)) {
			t.Fatalf("failure %d: got %d blocked until %s, want delay %v from %v", want, count, until, delay, now)
		}
		if delay > 0 {
			var limited *ErrRateLimited
			if err := s.checkRateLimitAt(ctx, now, "user:a"); !errors.As(err, &limited) || limited.RetryAfter != delay {
				t.Fatalf("delay %v: %v", delay, err)
			}
		}
		now = now.Add(delay)
		if err := s.checkRateLimitAt(ctx, now, "user:a"); err != nil {
			t.Fatal(err)
		}
	}
	for i, seconds := range []int{0, 0, 0, 0, 1, 2, 4, 8, 16, 32, 64, 128, 256, 300, 300} {
		record(i+1, time.Duration(seconds)*time.Second)
	}
	now = now.Add(15*time.Minute - time.Nanosecond)
	record(16, 5*time.Minute)
	now = now.Add(15 * time.Minute)
	record(1, 0)
}

func TestFailureCleanup(t *testing.T) {
	s := newAdmissionService(t)
	ctx := context.Background()
	db := s.store.Database
	now := time.Now()
	_, err := db.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?)
	INSERT INTO login_failures(subject, failures, blocked_until) SELECT 'old:'||i,7,? FROM n`, failureCleanupBatch+1, store.FormatTime(now.Add(-time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO login_failures(subject,failures,blocked_until) VALUES ('recent',2,?),('active',8,?)`, store.FormatTime(now.Add(-time.Minute)), store.FormatTime(now.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{1, 0} {
		if err := s.PurgeExpiredSessions(ctx); err != nil {
			t.Fatal(err)
		}
		var old, total int
		if err := db.QueryRow("SELECT sum(subject LIKE 'old:%'),count(*) FROM login_failures").Scan(&old, &total); err != nil || old != want || total != want+2 {
			t.Fatalf("old=%d total=%d err=%v", old, total, err)
		}
	}
}
