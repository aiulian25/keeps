package auth

import (
	"errors"
	"testing"
)

func TestAuthStoragePasskeyLookup(t *testing.T) {
	f := newCounterFixture(t, false)
	db := f.s.store.Database
	if _, err := db.Exec("ALTER TABLE passkeys RENAME TO unavailable"); err != nil {
		t.Fatal(err)
	}
	result, err := f.login(t, 1, 0)
	if err == nil || errors.Is(err, ErrPasskeyRejected) || errors.Is(err, ErrPasskeyChallenge) || result.Token != "" {
		t.Fatalf("lookup failure incorrectly classified: %v", err)
	}
	if _, err := db.Exec("ALTER TABLE unavailable RENAME TO passkeys"); err != nil {
		t.Fatal(err)
	}
	f.check(t, 0, false, false, 0)
	failures := func(want int) {
		t.Helper()
		var count int
		if err := db.QueryRow("SELECT coalesce(sum(failures),0) FROM login_failures WHERE subject=?", clientSubject(raceClient)).Scan(&count); err != nil || count != want {
			t.Fatalf("failure count %d want %d: %v", count, want, err)
		}
	}
	failures(0)
	if _, err := f.login(t, 2, 0); err != nil {
		t.Fatal(err)
	}
	f.check(t, 2, false, false, 1)
	f.handle = []byte("unknown synthetic user")
	if _, err := f.login(t, 3, 0); !errors.Is(err, ErrPasskeyRejected) {
		t.Fatalf("unknown handle: %v", err)
	}
	failures(1)
	f.check(t, 2, false, false, 1)
}
