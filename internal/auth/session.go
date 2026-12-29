package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/aiulian25/keeps/internal/audit"
	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/store"
)

const (
	secureCookieName      = "__Host-keeps_session"
	developmentCookieName = "keeps_session"
	lastSeenWriteInterval = time.Minute
	maximumUserAgentBytes = 200
)

var errNoSession = errors.New("no valid session")

type sessionRecord struct {
	ID                   int64
	tokenHash            []byte
	UserID               int64
	HouseholdID          int64
	Username             string
	CSRFToken            string
	AwaitingSecondFactor bool
	ReauthenticatedAt    string
}

func (s *Service) cookieName() string {
	if s.configuration.SecureCookies() {
		return secureCookieName
	}
	return developmentCookieName
}

// createSession stores a new session and returns its bearer token. Only the
// token's SHA-256 verifier is stored.
func (s *Service) createSession(ctx context.Context, executor audit.Executor, userID int64, awaitingSecondFactor bool, userAgent string) (string, time.Time, error) {
	token, err := randomToken()
	if err != nil {
		return "", time.Time{}, err
	}
	csrfToken, err := randomToken()
	if err != nil {
		return "", time.Time{}, err
	}
	now := time.Now()
	expires := now.Add(config.SessionAbsoluteLifetime)
	if awaitingSecondFactor {
		expires = now.Add(config.SecondFactorPendingTimeout)
	}
	if len(userAgent) > maximumUserAgentBytes {
		userAgent = userAgent[:maximumUserAgentBytes]
	}
	reauthenticated := sql.NullString{String: store.FormatTime(now), Valid: !awaitingSecondFactor}
	_, err = executor.ExecContext(ctx, `INSERT INTO sessions
		(user_id, token_hash, csrf_token, awaiting_second_factor, user_agent, created_at, last_seen_at, expires_at, reauthenticated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, tokenVerifier(token), csrfToken, awaitingSecondFactor, userAgent,
		store.FormatTime(now), store.FormatTime(now), store.FormatTime(expires), reauthenticated)
	return token, expires, err
}

// sessionIdleTime checks both limits using the stored timestamps. RFC3339Nano
// strings with different fractional precision need not sort chronologically.
func sessionIdleTime(lastSeen, expires string, now time.Time) (time.Duration, error) {
	deadline, err := store.ParseTime(expires)
	if err != nil {
		return 0, errors.New("invalid stored session deadline")
	}
	if !now.Before(deadline) {
		return 0, errNoSession
	}
	last, err := store.ParseTime(lastSeen)
	if err != nil {
		return 0, errors.New("invalid stored session activity timestamp")
	}
	if now.Sub(last) > config.SessionIdleTimeout {
		return 0, errNoSession
	}
	return now.Sub(last), nil
}

func (s *Service) lookupSession(ctx context.Context, token string) (sessionRecord, error) {
	record := sessionRecord{tokenHash: tokenVerifier(token)}
	var lastSeen, expires string
	var reauthenticated sql.NullString
	err := s.store.Database.QueryRowContext(ctx, `SELECT s.id, s.user_id, u.household_id, u.username, s.csrf_token,
			s.awaiting_second_factor, s.last_seen_at, s.expires_at, s.reauthenticated_at
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ?`, record.tokenHash).
		Scan(&record.ID, &record.UserID, &record.HouseholdID, &record.Username, &record.CSRFToken,
			&record.AwaitingSecondFactor, &lastSeen, &expires, &reauthenticated)
	if errors.Is(err, sql.ErrNoRows) {
		return sessionRecord{}, errNoSession
	}
	if err != nil {
		return sessionRecord{}, err
	}
	record.ReauthenticatedAt = reauthenticated.String

	now := time.Now()
	idle, err := sessionIdleTime(lastSeen, expires, now)
	if err != nil {
		if errors.Is(err, errNoSession) {
			s.store.Database.ExecContext(ctx, `DELETE FROM sessions WHERE id = ? AND token_hash = ?`, record.ID, record.tokenHash)
		}
		return sessionRecord{}, err
	}
	if idle > lastSeenWriteInterval {
		if _, err := s.store.Database.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id = ? AND token_hash = ?`, store.FormatTime(now), record.ID, record.tokenHash); err != nil {
			return sessionRecord{}, err
		}
	}
	return record, nil
}

// consumePendingSession must run in the issuance transaction. A numeric ID
// can be reused, so match the verifier from the original cookie as well.
// Any error, including expiry after lookup, rolls the deletion back.
func consumePendingSession(ctx context.Context, tx *sql.Tx, pending sessionRecord) error {
	var lastSeen, expires string
	err := tx.QueryRowContext(ctx, `DELETE FROM sessions
		WHERE id = ? AND user_id = ? AND token_hash = ? AND awaiting_second_factor = 1
		RETURNING last_seen_at, expires_at`, pending.ID, pending.UserID, pending.tokenHash).Scan(&lastSeen, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return errNoSession
	}
	if err != nil {
		return err
	}
	_, err = sessionIdleTime(lastSeen, expires, time.Now())
	return err
}

func (s *Service) sessionFromRequest(request *http.Request) (sessionRecord, error) {
	cookie, err := request.Cookie(s.cookieName())
	if err != nil || cookie.Value == "" {
		return sessionRecord{}, errNoSession
	}
	return s.lookupSession(request.Context(), cookie.Value)
}

func (s *Service) setSessionCookie(writer http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(writer, &http.Cookie{
		Name:     s.cookieName(),
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   s.configuration.SecureCookies(),
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearAuthCookie removes the session cookie (after a restore signs everyone out).
func (s *Service) ClearAuthCookie(writer http.ResponseWriter) {
	s.clearSessionCookie(writer)
}

func (s *Service) clearSessionCookie(writer http.ResponseWriter) {
	http.SetCookie(writer, &http.Cookie{
		Name:     s.cookieName(),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.configuration.SecureCookies(),
		SameSite: http.SameSiteLaxMode,
	})
}

// revokeSessions deletes every session of the user except keepSessionID
// (zero revokes all).
func revokeSessions(ctx context.Context, executor audit.Executor, userID int64, keepSessionID int64) error {
	_, err := executor.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id != ?`, userID, keepSessionID)
	return err
}

// Require the exact full session resolved by Protect, even if SQLite has
// reused its ID. The immediate transaction prevents changes until commit.
func requireFullSession(ctx context.Context, tx *sql.Tx, principal Principal) error {
	var lastSeen, expires string
	err := tx.QueryRowContext(ctx, `SELECT last_seen_at, expires_at FROM sessions
 WHERE id = ? AND user_id = ? AND token_hash = ? AND awaiting_second_factor = 0`,
		principal.SessionID, principal.UserID, principal.tokenHash).Scan(&lastSeen, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return errNoSession
	}
	if err != nil {
		return err
	}
	_, err = sessionIdleTime(lastSeen, expires, time.Now())
	return err
}

// RecentlyReauthenticated reports whether the principal confirmed their
// identity within the reauthentication window.
func RecentlyReauthenticated(principal Principal) bool {
	return ConfirmationValidFor(principal, 0)
}

// ConfirmationValidFor allows a short margin for a follow-up request.
func ConfirmationValidFor(principal Principal, margin time.Duration) bool {
	if principal.ReauthenticatedAt == "" {
		return false
	}
	moment, err := store.ParseTime(principal.ReauthenticatedAt)
	if err != nil {
		return false
	}
	return time.Since(moment)+margin <= config.ReauthenticationWindow
}

// PurgeExpiredSessions removes expired rows; called periodically.
func (s *Service) PurgeExpiredSessions(ctx context.Context) error {
	now := time.Now()
	_, err := s.store.Database.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ? OR last_seen_at < ?`,
		store.FormatTime(now), store.FormatTime(now.Add(-config.SessionIdleTimeout)))
	if err != nil {
		return err
	}
	_, err = s.store.Database.ExecContext(ctx, `DELETE FROM webauthn_challenges WHERE expires_at < ?`, store.FormatTime(now))
	if err != nil {
		return err
	}
	return s.purgeFailures(ctx, now)
}
