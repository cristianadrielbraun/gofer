package config

import (
	"context"
	"errors"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// FindOAuthAccount returns the owner's account signed in to the provider's
// account subject, or "" when there is none. Only that identity counts: an
// account with the same address on another provider, or connected another
// way, is a different mailbox, and an address match alone never lets a
// sign-in replace one. The account's address may differ from email, as after
// the address of the Google or Microsoft account changed; the sign-in then
// gives the account its new address (UpdateOAuthSignIn). Callers serialize
// setup through the central credential service.
func (s *UserAccountStore) FindOAuthAccount(ctx context.Context, owner, provider, subject, email string) (string, error) {
	var id string
	if strings.TrimSpace(subject) == "" {
		return "", errors.New("mailbox OAuth identity is required")
	}
	err := s.WithUser(ctx, owner, func(_ *AccountStore, db *storage.DB) error {
		rows, err := db.Read().QueryContext(ctx, `SELECT id,auth_method FROM accounts WHERE user_id=? AND COALESCE(is_deleting,0)=0 AND provider=? AND provider_account_id=?`, owner, provider, subject)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var candidate, method string
			if err := rows.Scan(&candidate, &method); err != nil {
				return err
			}
			if method != "oauth2" || (id != "" && id != candidate) {
				return ErrMailboxExists
			}
			id = candidate
		}
		return rows.Err()
	})
	return id, err
}

// UpdateOAuthSignIn gives an account what a successful sign-in to its Google
// or Microsoft account reports: its name and its current address, which
// changes when someone changes that account's primary address. It keeps the
// account's mail, settings and credentials. Only a verified sign-in may
// change the address; edits use UpdateOAuthMetadata, which keeps it. An
// account signed in to another Google or Microsoft account is
// storage.ErrAccountRoute.
func (s *UserAccountStore) UpdateOAuthSignIn(ctx context.Context, owner, id string, req *models.CreateAccountRequest) error {
	if req == nil || req.AuthMethod != "oauth2" || strings.TrimSpace(req.ProviderAccountID) == "" || strings.TrimSpace(req.EmailAddress) == "" {
		return errors.New("mailbox OAuth identity is required")
	}
	return s.WithAccountForUser(ctx, owner, id, func(_ *AccountStore, db *storage.DB) error {
		tx, err := db.Write().BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		result, err := tx.ExecContext(ctx, `UPDATE accounts SET display_name=?,email_address=?,updated_at=CURRENT_TIMESTAMP WHERE id=? AND user_id=? AND provider=? AND provider_account_id=? AND auth_method='oauth2' AND COALESCE(is_deleting,0)=0`, req.DisplayName, strings.TrimSpace(req.EmailAddress), id, owner, req.Provider, req.ProviderAccountID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return storage.ErrAccountRoute
		}
		if taken, err := mailboxConnectedTx(ctx, tx, id); err != nil {
			return err
		} else if taken {
			return ErrMailboxExists
		}
		return tx.Commit()
	})
}

// UpdateOAuthMetadata preserves transports, service preferences and secrets.
// Identity checks belong in the write itself so a concurrent edit cannot make
// an earlier snapshot authorize a different mailbox.
func (s *UserAccountStore) UpdateOAuthMetadata(ctx context.Context, owner, id string, req *models.CreateAccountRequest) error {
	if req == nil || req.AuthMethod != "oauth2" || strings.TrimSpace(req.ProviderAccountID) == "" {
		return errors.New("mailbox OAuth identity is required")
	}
	return s.WithAccountForUser(ctx, owner, id, func(_ *AccountStore, db *storage.DB) error {
		result, err := db.Write().ExecContext(ctx, `UPDATE accounts SET display_name=?,updated_at=CURRENT_TIMESTAMP WHERE id=? AND user_id=? AND provider=? AND provider_account_id=? AND auth_method='oauth2' AND email_address=? COLLATE NOCASE AND COALESCE(is_deleting,0)=0`, req.DisplayName, id, owner, req.Provider, req.ProviderAccountID, req.EmailAddress)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return storage.ErrAccountRoute
		}
		return nil
	})
}
