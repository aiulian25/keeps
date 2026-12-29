package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/aiulian25/keeps/internal/audit"
	"github.com/aiulian25/keeps/internal/store"
)

var (
	ErrInvalidCredentials = errors.New("invalid_credentials")
	ErrInvalidCode        = errors.New("invalid_code")
)

type SignInResult struct {
	Token                string
	Expires              time.Time
	AwaitingSecondFactor bool
}

type userCredentials struct {
	ID           int64
	HouseholdID  int64
	PasswordHash string
	TOTPEnabled  bool
}

func (s *Service) findUserByUsername(ctx context.Context, username string) (userCredentials, error) {
	var user userCredentials
	err := s.store.Database.QueryRowContext(ctx, `SELECT u.id, u.household_id, u.password_hash, coalesce(t.enabled, 0)
		FROM users u LEFT JOIN totp_credentials t ON t.user_id = u.id WHERE u.username = ?`, strings.TrimSpace(username)).
		Scan(&user.ID, &user.HouseholdID, &user.PasswordHash, &user.TOTPEnabled)
	return user, err
}

// rowQuerier is a database or a transaction.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, arguments ...any) *sql.Row
}

func findUserByID(ctx context.Context, querier rowQuerier, userID int64) (userCredentials, error) {
	var user userCredentials
	err := querier.QueryRowContext(ctx, `SELECT u.id, u.household_id, u.password_hash, coalesce(t.enabled, 0)
		FROM users u LEFT JOIN totp_credentials t ON t.user_id = u.id WHERE u.id = ?`, userID).
		Scan(&user.ID, &user.HouseholdID, &user.PasswordHash, &user.TOTPEnabled)
	return user, err
}

// SignInWithPassword implements the password row of the login policy: when
// TOTP is enabled the session is created in an "awaiting second factor" state
// that grants no access until the code is verified.
func (s *Service) SignInWithPassword(ctx context.Context, username string, password string, userAgent string, clientAddress string) (SignInResult, error) {
	subjects := []string{userSubject(username), clientSubject(clientAddress)}
	if err := s.checkRateLimit(ctx, subjects...); err != nil {
		return SignInResult{}, err
	}

	user, err := s.findUserByUsername(ctx, username)
	if errors.Is(err, sql.ErrNoRows) {
		s.verifyAgainstDummy(ctx, password)
		return SignInResult{}, s.failedAttempt(ctx, ErrInvalidCredentials, subjects...)
	}
	if err != nil {
		return SignInResult{}, err
	}
	valid, err := s.VerifyPassword(ctx, password, user.PasswordHash)
	if err != nil {
		return SignInResult{}, err
	}
	var result SignInResult
	if valid {
		result, err = s.issuePasswordSession(ctx, user, userAgent, userSubject(username))
	}
	rejected := !valid || errors.Is(err, ErrInvalidCredentials)
	if rejected {
		err = s.failedAttempt(ctx, ErrInvalidCredentials, subjects...)
		audit.Record(ctx, s.store.Database, user.HouseholdID, user.ID, audit.SignInFailed, "")
		return SignInResult{}, err
	}
	if err != nil {
		return SignInResult{}, err
	}
	return result, nil
}

// issuePasswordSession reads the account again in the transaction that
// creates the session. A password changed, or a second factor enabled, while
// the password was being checked decides the outcome, so the change's own
// sign-out of existing sessions can't be outrun.
func (s *Service) issuePasswordSession(ctx context.Context, verified userCredentials, userAgent, subject string) (SignInResult, error) {
	var result SignInResult
	err := s.store.Transaction(ctx, func(transaction *sql.Tx) error {
		current, err := findUserByID(ctx, transaction, verified.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidCredentials
		}
		if err != nil {
			return err
		}
		if current.PasswordHash != verified.PasswordHash {
			return ErrInvalidCredentials
		}
		if err := clearFailures(ctx, transaction, subject); err != nil {
			return err
		}
		token, expires, err := s.createSession(ctx, transaction, current.ID, current.TOTPEnabled, userAgent)
		if err != nil {
			return err
		}
		result = SignInResult{Token: token, Expires: expires, AwaitingSecondFactor: current.TOTPEnabled}
		if current.TOTPEnabled {
			return nil
		}
		return audit.Record(ctx, transaction, current.HouseholdID, current.ID, audit.SignedIn, "password")
	})
	return result, err
}

// CompleteSecondFactor exchanges a pending session plus a valid TOTP or
// recovery code for a full session.
func (s *Service) CompleteSecondFactor(ctx context.Context, pending sessionRecord, code string, recoveryCode string, userAgent string) (SignInResult, error) {
	if !pending.AwaitingSecondFactor {
		return SignInResult{}, ErrInvalidCode
	}
	subject := codeSubjectPrefix + userSubject(pending.Username)
	if err := s.checkRateLimit(ctx, subject); err != nil {
		return SignInResult{}, err
	}

	var result SignInResult
	err := s.store.Transaction(ctx, func(transaction *sql.Tx) error {
		if err := consumePendingSession(ctx, transaction, pending); err != nil {
			return err
		}
		accepted, method, err := s.verifySecondFactor(ctx, transaction, pending.UserID, code, recoveryCode)
		if err != nil {
			return err
		}
		if !accepted {
			return ErrInvalidCode
		}
		if err := clearFailures(ctx, transaction, subject); err != nil {
			return err
		}
		token, expires, err := s.createSession(ctx, transaction, pending.UserID, false, userAgent)
		if err != nil {
			return err
		}
		if method == "recovery_code" {
			if err := recordDisableProof(ctx, transaction, pending.UserID, tokenVerifier(token), true); err != nil {
				return err
			}
		}
		result = SignInResult{Token: token, Expires: expires}
		return audit.Record(ctx, transaction, pending.HouseholdID, pending.UserID, audit.SignedIn, "password+"+method)
	})
	if err != nil {
		if errors.Is(err, ErrInvalidCode) {
			err = s.failedAttempt(ctx, err, subject)
		}
		return SignInResult{}, err
	}
	return result, nil
}

// verifySecondFactor checks a TOTP code, or else a one-use recovery code.
func (s *Service) verifySecondFactor(ctx context.Context, transaction *sql.Tx, userID int64, code string, recoveryCode string) (bool, string, error) {
	if strings.TrimSpace(recoveryCode) != "" {
		used, err := consumeRecoveryCode(ctx, transaction, userID, recoveryCode)
		return used, "recovery_code", err
	}
	accepted, err := s.verifyTOTP(ctx, transaction, userID, code, true)
	return accepted, "totp", err
}

// Reauthenticate confirms the signed-in user's identity before sensitive
// actions: current password, plus TOTP (or a recovery code) when enrolled.
func (s *Service) Reauthenticate(ctx context.Context, principal Principal, password string, code string, recoveryCode string) error {
	return s.reauthenticate(ctx, principal, password, code, recoveryCode, false)
}

func (s *Service) reauthenticate(ctx context.Context, principal Principal, password, code, recoveryCode string, forDisable bool) error {
	verified, err := s.verifyCurrentPassword(ctx, principal, password)
	if err != nil {
		return err
	}
	return s.renewConfirmation(ctx, principal, verified, code, recoveryCode, forDisable)
}

func (s *Service) renewConfirmation(ctx context.Context, principal Principal, verified userCredentials, code, recoveryCode string, forDisable bool) error {
	return s.commitIdentity(ctx, principal, verified, code, recoveryCode, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE sessions SET reauthenticated_at = ?
			WHERE id = ? AND user_id = ? AND token_hash = ? AND awaiting_second_factor = 0`,
			store.Now(), principal.SessionID, principal.UserID, principal.tokenHash)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return errNoSession
		}
		if verified.TOTPEnabled && (forDisable || strings.TrimSpace(recoveryCode) != "") {
			return recordDisableProof(ctx, tx, principal.UserID, principal.tokenHash, !forDisable)
		}
		return nil
	})
}

// Keep expensive password verification outside the SQLite writer lock.
func (s *Service) verifyCurrentPassword(ctx context.Context, principal Principal, password string) (userCredentials, error) {
	subject := userSubject(principal.Username)
	if err := s.checkRateLimit(ctx, subject); err != nil {
		return userCredentials{}, err
	}
	user, err := findUserByID(ctx, s.store.Database, principal.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return userCredentials{}, errNoSession
	}
	if err != nil {
		return userCredentials{}, err
	}
	valid, err := s.VerifyPassword(ctx, password, user.PasswordHash)
	if err != nil {
		return userCredentials{}, err
	}
	if !valid {
		return userCredentials{}, s.failedAttempt(ctx, ErrInvalidCredentials, subject)
	}
	return user, nil
}

// Bind the password snapshot to the live session and check the current
// factor in the same transaction as the action that consumes the proof.
func (s *Service) commitIdentity(ctx context.Context, principal Principal, verified userCredentials, code, recoveryCode string, apply func(*sql.Tx) error) error {
	err := s.store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := requireFullSession(ctx, tx, principal); err != nil {
			return err
		}
		current, err := findUserByID(ctx, tx, principal.UserID)
		if err != nil {
			return err
		}
		if current.ID != verified.ID || current.PasswordHash != verified.PasswordHash {
			return ErrInvalidCredentials
		}
		if current.TOTPEnabled != verified.TOTPEnabled {
			return ErrInvalidCode
		}
		if current.TOTPEnabled {
			accepted, _, err := s.verifySecondFactor(ctx, tx, current.ID, code, recoveryCode)
			if err != nil {
				return err
			}
			if !accepted {
				return ErrInvalidCode
			}
		}
		return apply(tx)
	})
	if errors.Is(err, ErrInvalidCode) {
		err = s.failedAttempt(ctx, err, userSubject(principal.Username))
	}
	return err
}

func (s *Service) SignOut(ctx context.Context, principal Principal) error {
	return s.store.Transaction(ctx, func(tx *sql.Tx) error {
		var deleted int64
		err := tx.QueryRowContext(ctx, `DELETE FROM sessions WHERE id = ? AND token_hash = ? RETURNING id`, principal.SessionID, principal.tokenHash).Scan(&deleted)
		if errors.Is(err, sql.ErrNoRows) {
			return errNoSession
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, principal.HouseholdID, principal.UserID, audit.SignedOut, "")
	})
}

type SessionSummary struct {
	Generation string `json:"generation"`
	ID         int64  `json:"id"`
	UserAgent  string `json:"userAgent"`
	CreatedAt  string `json:"createdAt"`
	LastSeenAt string `json:"lastSeenAt"`
	Current    bool   `json:"current"`
}

func (s *Service) ListSessions(ctx context.Context, principal Principal) ([]SessionSummary, error) {
	return s.listSessionsAt(ctx, principal, time.Now())
}

func (s *Service) listSessionsAt(ctx context.Context, principal Principal, now time.Time) ([]SessionSummary, error) {
	rows, err := s.store.Database.QueryContext(ctx, `SELECT generation, id, user_agent, created_at, last_seen_at, expires_at FROM sessions
		WHERE user_id = ? AND awaiting_second_factor = 0 ORDER BY last_seen_at DESC`, principal.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []SessionSummary{}
	for rows.Next() {
		var summary SessionSummary
		var expires string
		if err := rows.Scan(&summary.Generation, &summary.ID, &summary.UserAgent, &summary.CreatedAt, &summary.LastSeenAt, &expires); err != nil {
			return nil, err
		}
		// Use the same deadlines as session lookup, without updating activity
		// or waiting for maintenance to remove expired rows.
		if _, err := sessionIdleTime(summary.LastSeenAt, expires, now); errors.Is(err, errNoSession) {
			continue
		} else if err != nil {
			return nil, err
		}
		summary.Current = summary.ID == principal.SessionID
		sessions = append(sessions, summary)
	}
	return sessions, rows.Err()
}

func (s *Service) RevokeSession(ctx context.Context, principal Principal, sessionID int64, generation string) error {
	return s.store.Database.QueryRowContext(ctx, `DELETE FROM sessions
		WHERE id = ? AND user_id = ? AND generation = ? RETURNING id`,
		sessionID, principal.UserID, generation).Scan(&sessionID)
}

func (s *Service) RevokeOtherSessions(ctx context.Context, principal Principal) error {
	if err := revokeSessions(ctx, s.store.Database, principal.UserID, principal.SessionID); err != nil {
		return err
	}
	return audit.Record(ctx, s.store.Database, principal.HouseholdID, principal.UserID, audit.SessionsRevoked, "")
}
