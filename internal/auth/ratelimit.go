package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/store"
)

const (
	// Measure inactivity from the end of the last delay, including legacy rows.
	failureWindow       = 15 * time.Minute
	failureCleanupBatch = 256

	userSubjectPrefix   = "user:"
	clientSubjectPrefix = "client:"
	setupSubjectPrefix  = "setup:"
	codeSubjectPrefix   = "code:"
	// passkeyBeginSubjectPrefix counts passkey sign-in starts per client;
	// a completed passkey sign-in clears it.
	passkeyBeginSubjectPrefix = "passkey-begin:"
)

// ErrRateLimited carries how long the caller must wait.
type ErrRateLimited struct {
	RetryAfter time.Duration
}

func (e *ErrRateLimited) Error() string {
	return "too many attempts"
}

func userSubject(username string) string {
	// Trimmed like the account lookup, so every accepted spelling of one
	// username shares the same counter.
	return userSubjectPrefix + strings.ToLower(strings.TrimSpace(username))
}

func clientSubject(address string) string {
	return clientSubjectPrefix + address
}

// checkRateLimit returns ErrRateLimited when any subject is in a delay
// period. Delays grow progressively but always expire, so an attacker cannot
// lock the owner out permanently.
func (s *Service) checkRateLimit(ctx context.Context, subjects ...string) error {
	return s.checkRateLimitAt(ctx, time.Now(), subjects...)
}

func (s *Service) checkRateLimitAt(ctx context.Context, now time.Time, subjects ...string) error {
	for _, subject := range subjects {
		var blockedUntil string
		err := s.store.Database.QueryRowContext(ctx, `SELECT blocked_until FROM login_failures WHERE subject = ?`, subject).Scan(&blockedUntil)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		until, err := store.ParseTime(blockedUntil)
		if err != nil {
			return err
		}
		if now.Before(until) {
			return &ErrRateLimited{RetryAfter: (until.Sub(now) + time.Second - 1).Truncate(time.Second)}
		}
	}
	return nil
}

func (s *Service) recordFailure(ctx context.Context, subjects ...string) error {
	// BEGIN IMMEDIATE takes the writer lock before reading any counters.
	return s.store.Transaction(ctx, func(tx *sql.Tx) error {
		return recordFailuresAt(ctx, tx, time.Now(), subjects...)
	})
}

func recordFailuresAt(ctx context.Context, tx *sql.Tx, now time.Time, subjects ...string) error {
	for _, subject := range subjects {
		var failures int
		var previous string
		err := tx.QueryRowContext(ctx, `SELECT failures, blocked_until FROM login_failures WHERE subject = ?`, subject).Scan(&failures, &previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			until, err := store.ParseTime(previous)
			if err != nil {
				return err
			}
			if !now.Before(until.Add(failureWindow)) {
				failures = 0
			}
		}
		failures++
		blockedUntil := now.Add(delayAfter(failures))
		_, err = tx.ExecContext(ctx, `INSERT INTO login_failures (subject, failures, blocked_until) VALUES (?, ?, ?)
			ON CONFLICT(subject) DO UPDATE SET failures = excluded.failures, blocked_until = excluded.blocked_until`,
			subject, failures, store.FormatTime(blockedUntil))
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) failedAttempt(ctx context.Context, rejection error, subjects ...string) error {
	if err := s.recordFailure(ctx, subjects...); err != nil {
		return err
	}
	return rejection
}

func clearFailures(ctx context.Context, tx *sql.Tx, subject string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM login_failures WHERE subject = ?`, subject)
	return err
}

func (s *Service) purgeFailures(ctx context.Context, now time.Time) error {
	// Compare UTC prefixes so variable fractional precision never retires
	// a row early. Leave the entire cutoff second for the next sweep.
	cutoff := now.Add(-failureWindow).UTC().Format("2006-01-02T15:04:05")
	_, err := s.store.Database.ExecContext(ctx, `DELETE FROM login_failures WHERE subject IN
		(SELECT subject FROM login_failures WHERE blocked_until < ? LIMIT ?)`, cutoff, failureCleanupBatch)
	return err
}

func delayAfter(failures int) time.Duration {
	excess := failures - config.LoginFailuresBeforeDelay
	if excess < 0 {
		return 0
	}
	delay := config.LoginDelayBase
	for step := 0; step < excess && delay < config.LoginDelayMaximum; step++ {
		delay *= 2
	}
	return min(delay, config.LoginDelayMaximum)
}
