package integration

import (
	"context"
	"time"
)

type GoogleAccount struct {
	PrincipalID     string
	AccountID       string
	Address         string
	MailGranted     bool
	CalendarGranted bool
	MailEnabled     bool
	CalendarEnabled bool
	ConnectedAt     time.Time
}

type GoogleAccounts interface {
	SaveGoogleAccount(context.Context, GoogleAccount) error
	ListGoogleAccounts(ctx context.Context, principalID string) ([]GoogleAccount, error)
	DeleteGoogleAccount(ctx context.Context, principalID, accountID string) (bool, error)
	// One Google account may belong to one principal only.
	GoogleAccountOwner(ctx context.Context, accountID string) (string, bool, error)
}
