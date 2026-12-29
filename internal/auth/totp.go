package auth

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"image/png"
	"strconv"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/aiulian25/keeps/internal/audit"
	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/store"
)

const (
	totpIssuer        = "Keeps"
	totpDigits        = otp.DigitsSix
	totpQRCodePixels  = 200
	totpSecretPurpose = "totp-secret:"
	recoveryCodeSize  = 12
	pngDataURLPrefix  = "data:image/png;base64,"
)

var (
	ErrTOTPAlreadyEnabled = errors.New("totp_already_enabled")
	ErrTOTPNotStarted     = errors.New("totp_not_started")
	ErrTOTPNotEnabled     = errors.New("totp_not_enabled")
)

type TOTPSetup struct {
	Secret     string `json:"secret"`
	URI        string `json:"uri"`
	QRCodePNG  string `json:"qrCode"`
	AccountTag string `json:"account"`
}

func secretPurpose(userID int64) string {
	return totpSecretPurpose + strconv.FormatInt(userID, 10)
}

// BeginTOTP creates a not-yet-enabled secret. It only takes effect after
// ConfirmTOTP verifies a code from the user's authenticator.
func (s *Service) BeginTOTP(ctx context.Context, principal Principal) (TOTPSetup, error) {
	var enabled bool
	err := s.store.Database.QueryRowContext(ctx, `SELECT enabled FROM totp_credentials WHERE user_id = ?`, principal.UserID).Scan(&enabled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return TOTPSetup{}, err
	}
	if enabled {
		return TOTPSetup{}, ErrTOTPAlreadyEnabled
	}

	key, err := totp.Generate(totp.GenerateOpts{Issuer: totpIssuer, AccountName: principal.Username, Digits: totpDigits, Period: config.TOTPPeriodSeconds})
	if err != nil {
		return TOTPSetup{}, err
	}
	sealed, err := s.keys.Seal([]byte(key.Secret()), secretPurpose(principal.UserID))
	if err != nil {
		return TOTPSetup{}, err
	}
	// Confirmation may have committed since the initial enabled check.
	result, err := s.store.Database.ExecContext(ctx, `INSERT INTO totp_credentials (user_id, encrypted_secret, enabled, last_used_step, created_at)
		VALUES (?, ?, 0, 0, ?) ON CONFLICT(user_id) DO UPDATE SET
			encrypted_secret = excluded.encrypted_secret, last_used_step = 0, created_at = excluded.created_at
		WHERE totp_credentials.enabled = 0`,
		principal.UserID, sealed, store.Now())
	if err != nil {
		return TOTPSetup{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return TOTPSetup{}, err
	}
	if changed != 1 {
		return TOTPSetup{}, ErrTOTPAlreadyEnabled
	}

	image, err := key.Image(totpQRCodePixels, totpQRCodePixels)
	if err != nil {
		return TOTPSetup{}, err
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image); err != nil {
		return TOTPSetup{}, err
	}
	return TOTPSetup{
		Secret:     key.Secret(),
		URI:        key.URL(),
		QRCodePNG:  pngDataURLPrefix + base64.StdEncoding.EncodeToString(encoded.Bytes()),
		AccountTag: principal.Username,
	}, nil
}

type factorChangeResult struct {
	token     string
	csrfToken string
	expires   time.Time
	codes     []string
}

var errFactorStale = errors.New("factor change requires recent confirmation")

// changeFactor rechecks the caller after acquiring the writer lock. Nothing
// from the callback (including plaintext recovery codes) escapes on failure.
func (s *Service) changeFactor(ctx context.Context, principal Principal, event string, change func(*sql.Tx, *factorChangeResult) error) (factorChangeResult, error) {
	var result factorChangeResult
	err := s.store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := requireFullSession(ctx, tx, principal); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(reauthenticated_at,'') FROM sessions WHERE token_hash = ?`, principal.tokenHash).Scan(&principal.ReauthenticatedAt); err != nil {
			return err
		}
		if !RecentlyReauthenticated(principal) {
			return errFactorStale
		}
		if err := change(tx, &result); err != nil {
			return err
		}
		if err := rotateFactorSession(ctx, tx, principal, &result); err != nil {
			return err
		}
		return audit.Record(ctx, tx, principal.HouseholdID, principal.UserID, event, "")
	})
	if err != nil {
		return factorChangeResult{}, err
	}
	return result, nil
}

// Issue a distinct row before revocation, retaining the caller's absolute
// expiry and confirmation deadline. Rotation alone is not a new login.
func rotateFactorSession(ctx context.Context, tx *sql.Tx, principal Principal, result *factorChangeResult) error {
	token, err := randomToken()
	if err != nil {
		return err
	}
	csrf, err := randomToken()
	if err != nil {
		return err
	}
	now := store.Now()
	var id int64
	var expires string
	err = tx.QueryRowContext(ctx, `INSERT INTO sessions
		(user_id, token_hash, csrf_token, user_agent, created_at, last_seen_at, expires_at, reauthenticated_at)
		SELECT user_id, ?, ?, user_agent, ?, ?, expires_at, reauthenticated_at FROM sessions
		WHERE id = ? AND user_id = ? AND token_hash = ? AND awaiting_second_factor = 0
		RETURNING id, expires_at`, tokenVerifier(token), csrf, now, now, principal.SessionID, principal.UserID, principal.tokenHash).Scan(&id, &expires)
	if err != nil {
		return err
	}
	result.expires, err = store.ParseTime(expires)
	if err != nil {
		return err
	}
	result.token, result.csrfToken = token, csrf
	return revokeSessions(ctx, tx, principal.UserID, id)
}

// ConfirmTOTP enables the factor and returns freshly generated recovery codes,
// which are shown once and stored only as verifiers.
func (s *Service) ConfirmTOTP(ctx context.Context, principal Principal, code string) (factorChangeResult, error) {
	return s.changeFactor(ctx, principal, audit.TOTPEnabled, func(transaction *sql.Tx, result *factorChangeResult) error {
		var enabled bool
		err := transaction.QueryRowContext(ctx, `SELECT enabled FROM totp_credentials WHERE user_id = ?`, principal.UserID).Scan(&enabled)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTOTPNotStarted
		}
		if err != nil {
			return err
		}
		if enabled {
			return ErrTOTPAlreadyEnabled
		}
		accepted, err := s.verifyTOTP(ctx, transaction, principal.UserID, code, false)
		if err != nil {
			return err
		}
		if !accepted {
			return ErrInvalidCode
		}
		if _, err := transaction.ExecContext(ctx, `UPDATE totp_credentials SET enabled = 1 WHERE user_id = ?`, principal.UserID); err != nil {
			return err
		}
		result.codes, err = replaceRecoveryCodes(ctx, transaction, principal.UserID)
		return err
	})
}

// A lost-device login or ordinary renewal using the final recovery code
// must leave a way to remove the authenticator without replaying that code.
func recordDisableProof(ctx context.Context, tx *sql.Tx, userID int64, tokenHash []byte, onlyIfLast bool) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO totp_disable_proofs(token_hash,user_id,verified_at)
		SELECT token_hash, user_id, reauthenticated_at FROM sessions
		WHERE token_hash = ? AND user_id = ? AND awaiting_second_factor = 0
			AND (? = 0 OR NOT EXISTS (SELECT 1 FROM recovery_codes WHERE user_id = ? AND used_at IS NULL))
		ON CONFLICT(token_hash) DO UPDATE SET verified_at = excluded.verified_at, user_id = excluded.user_id`,
		tokenHash, userID, onlyIfLast, userID)
	return err
}

func (s *Service) DisableTOTP(ctx context.Context, principal Principal, code, recoveryCode string) (factorChangeResult, error) {
	subject := codeSubjectPrefix + userSubject(principal.Username)
	if err := s.checkRateLimit(ctx, subject); err != nil {
		return factorChangeResult{}, err
	}
	result, err := s.changeFactor(ctx, principal, audit.TOTPDisabled, func(transaction *sql.Tx, _ *factorChangeResult) error {
		var proven bool
		err := transaction.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sessions s JOIN totp_disable_proofs p
			ON p.token_hash = s.token_hash AND p.user_id = s.user_id AND p.verified_at = s.reauthenticated_at
			WHERE s.token_hash = ?)`, principal.tokenHash).Scan(&proven)
		if err != nil {
			return err
		}
		if code != "" && recoveryCode != "" {
			return ErrInvalidCode
		}
		if !proven || code != "" || recoveryCode != "" {
			accepted, _, err := s.verifySecondFactor(ctx, transaction, principal.UserID, code, recoveryCode)
			if err != nil {
				return err
			}
			if !accepted {
				return ErrInvalidCode
			}
		}
		var removed int64
		err = transaction.QueryRowContext(ctx, `DELETE FROM totp_credentials WHERE user_id = ? AND enabled = 1 RETURNING user_id`, principal.UserID).Scan(&removed)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTOTPNotEnabled
		}
		if err != nil {
			return err
		}
		if _, err := transaction.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, principal.UserID); err != nil {
			return err
		}
		return clearFailures(ctx, transaction, subject)
	})
	if errors.Is(err, ErrInvalidCode) {
		err = s.failedAttempt(ctx, err, subject)
	}
	return result, err
}

func (s *Service) RegenerateRecoveryCodes(ctx context.Context, principal Principal) (factorChangeResult, error) {
	return s.changeFactor(ctx, principal, audit.RecoveryCodesReset, func(transaction *sql.Tx, result *factorChangeResult) error {
		var enabled bool
		err := transaction.QueryRowContext(ctx, `SELECT enabled FROM totp_credentials WHERE user_id = ?`, principal.UserID).Scan(&enabled)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTOTPNotEnabled
		}
		if err != nil {
			return err
		}
		if !enabled {
			return ErrTOTPNotEnabled
		}
		result.codes, err = replaceRecoveryCodes(ctx, transaction, principal.UserID)
		return err
	})
}

// verifyTOTP accepts a code within the allowed clock skew and rejects any
// time step at or before the last accepted one, so a code cannot be replayed.
func (s *Service) verifyTOTP(ctx context.Context, transaction *sql.Tx, userID int64, code string, requireEnabled bool) (bool, error) {
	var sealed []byte
	var enabled bool
	var lastUsedStep int64
	err := transaction.QueryRowContext(ctx, `SELECT encrypted_secret, enabled, last_used_step FROM totp_credentials WHERE user_id = ?`, userID).
		Scan(&sealed, &enabled, &lastUsedStep)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if requireEnabled && !enabled {
		return false, nil
	}
	secret, err := s.keys.Open(sealed, secretPurpose(userID))
	if err != nil {
		return false, err
	}

	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	period := int64(config.TOTPPeriodSeconds)
	currentStep := time.Now().Unix() / period
	for offset := -int64(config.TOTPAllowedSkewSteps); offset <= int64(config.TOTPAllowedSkewSteps); offset++ {
		step := currentStep + offset
		if step <= lastUsedStep {
			continue
		}
		expected, err := totp.GenerateCodeCustom(string(secret), time.Unix(step*period, 0), totp.ValidateOpts{
			Period: uint(period), Digits: totpDigits, Algorithm: otp.AlgorithmSHA1,
		})
		if err != nil {
			return false, err
		}
		if subtle.ConstantTimeCompare([]byte(expected), []byte(code)) != 1 {
			continue
		}
		_, err = transaction.ExecContext(ctx, `UPDATE totp_credentials SET last_used_step = ? WHERE user_id = ?`, step, userID)
		return err == nil, err
	}
	return false, nil
}

func replaceRecoveryCodes(ctx context.Context, transaction *sql.Tx, userID int64) ([]string, error) {
	if _, err := transaction.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return nil, err
	}
	codes := make([]string, 0, config.RecoveryCodeCount)
	for range config.RecoveryCodeCount {
		code, err := generateCode(recoveryCodeSize)
		if err != nil {
			return nil, err
		}
		if _, err := transaction.ExecContext(ctx, `INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, ?)`, userID, setupCodeVerifier(code)); err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	return codes, nil
}

func consumeRecoveryCode(ctx context.Context, transaction *sql.Tx, userID int64, code string) (bool, error) {
	result, err := transaction.ExecContext(ctx, `UPDATE recovery_codes SET used_at = ? WHERE user_id = ? AND code_hash = ? AND used_at IS NULL`,
		store.Now(), userID, setupCodeVerifier(code))
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if changed != 1 {
		return false, nil
	}
	var householdID int64
	if err := transaction.QueryRowContext(ctx, `SELECT household_id FROM users WHERE id = ?`, userID).Scan(&householdID); err != nil {
		return false, err
	}
	return true, audit.Record(ctx, transaction, householdID, userID, audit.RecoveryCodeUsed, "")
}

func (s *Service) remainingRecoveryCodes(ctx context.Context, userID int64) (int, error) {
	var count int
	err := s.store.Database.QueryRowContext(ctx, `SELECT count(*) FROM recovery_codes WHERE user_id = ? AND used_at IS NULL`, userID).Scan(&count)
	return count, err
}
