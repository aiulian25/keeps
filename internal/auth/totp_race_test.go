package auth

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/store"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// Interpose only on the late setup's write. Confirmation uses the normal
// service connection to the same SQLite file while BeginTOTP is paused.
type setupConnector struct {
	driver      driver.Driver
	path        string
	beforeWrite func()
}

func (c setupConnector) Driver() driver.Driver { return c.driver }

func (c setupConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.path)
	if err != nil {
		return nil, err
	}
	return setupConn{conn, c.beforeWrite}, nil
}

type setupConn struct {
	driver.Conn
	beforeWrite func()
}

func (c setupConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "INSERT INTO totp_credentials") {
		c.beforeWrite()
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func TestLateTOTPSetupPreservesConfirmedAuthenticator(t *testing.T) {
	service, owner := claimedForRace(t)
	ctx := t.Context()
	first, err := service.BeginTOTP(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := service.BeginTOTP(ctx, owner)
	if err != nil || setup.Secret == "" || setup.Secret == first.Secret {
		t.Fatalf("could not restart unconfirmed setup: %v", err)
	}
	codeAt := func(at time.Time) string {
		code, err := totp.GenerateCodeCustom(setup.Secret, at, totp.ValidateOpts{
			Period: config.TOTPPeriodSeconds, Digits: totpDigits, Algorithm: otp.AlgorithmSHA1,
		})
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	db := service.store.Database
	step := func() int64 {
		var value int64
		if err := db.QueryRow("SELECT last_used_step FROM totp_credentials WHERE user_id = ? AND enabled = 1", owner.UserID).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	var change factorChangeResult
	var confirmed int64
	lateDB := sql.OpenDB(setupConnector{db.Driver(), service.store.Path(), func() {
		var err error
		change, err = service.ConfirmTOTP(ctx, owner, codeAt(time.Now()))
		if err != nil {
			t.Fatal(err)
		}
		confirmed = step()
	}})
	defer lateDB.Close()
	late := &Service{store: &store.Store{Database: lateDB}, keys: service.keys}
	result, err := late.BeginTOTP(ctx, owner)
	if !errors.Is(err, ErrTOTPAlreadyEnabled) || result != (TOTPSetup{}) {
		t.Errorf("expected conflict without setup material, got error %v", err)
	}
	codes := change.codes
	owner = principalForToken(t, service, change.token)
	if confirmed == 0 || len(codes) != config.RecoveryCodeCount {
		t.Fatal("intervening confirmation did not complete")
	}
	if step() != confirmed {
		t.Error("late setup reset the confirmed step")
	}
	var sessions int
	if err := db.QueryRow("SELECT count(*) FROM sessions WHERE id = ? AND user_id = ?", owner.SessionID, owner.UserID).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("owner session lost: %v", err)
	}
	if count, err := service.remainingRecoveryCodes(ctx, owner.UserID); err != nil || count != len(codes) {
		t.Fatal("recovery codes lost")
	}
	next := time.Unix((confirmed+1)*int64(config.TOTPPeriodSeconds), 0)
	if err := service.Reauthenticate(ctx, owner, racePassword, codeAt(next), ""); err != nil {
		t.Errorf("confirmed authenticator failed: %v", err)
	}
	if err := service.Reauthenticate(ctx, owner, racePassword, "", codes[0]); err != nil {
		t.Errorf("original recovery code failed: %v", err)
	}
}
