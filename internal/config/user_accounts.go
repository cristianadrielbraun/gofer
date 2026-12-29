package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// UserAccountStore adapts the existing account repository to explicit leased
// user stores. It is not enabled by main yet. Instance transport policy remains
// central, while mailbox configuration and encrypted passwords have one local
// authoritative copy. OAuth credentials and workers require separate wiring.
type UserAccountStore struct {
	routing *storage.AccountRouting
	base    *AccountStore
}

// Routing identifies the coordinator used by this scoped repository facade.
func (s *UserAccountStore) Routing() *storage.AccountRouting { return s.routing }

func (s *UserAccountStore) UpdateAccount(ctx context.Context, userID, accountID string, req *models.CreateAccountRequest) error {
	if req == nil {
		return errors.New("account request is required")
	}
	copy := *req
	return s.WithAccountForUser(ctx, userID, accountID, func(local *AccountStore, _ *storage.DB) error {
		return local.updateAccount(ctx, accountID, userID, &copy)
	})
}

// SaveAcceptedPassword keeps a password the account's own server has just
// accepted, as if it had been typed in the account's settings, and reports
// whether it wasn't the saved one already. A separate password for sending
// stays. check gets the account as it is now and can refuse with an error.
func (s *UserAccountStore) SaveAcceptedPassword(ctx context.Context, userID, accountID, password string, check func(*models.AccountConfig) error) (changed bool, err error) {
	err = s.WithAccountForUser(ctx, userID, accountID, func(local *AccountStore, _ *storage.DB) error {
		cfg, err := local.GetConfig(ctx, accountID)
		if err != nil {
			return err
		}
		if err := check(cfg); err != nil {
			return err
		}
		// A saved password that can't be read is replaced as well.
		if saved, err := local.DecryptPassword(ctx, accountID); err == nil && saved == password {
			return nil
		}
		changed = true
		return local.updateAccount(ctx, accountID, userID, &models.CreateAccountRequest{Provider: cfg.Provider, Password: password})
	})
	return changed && err == nil, err
}

func NewUserAccountStore(routing *storage.AccountRouting, secretKey []byte) (*UserAccountStore, error) {
	if routing == nil {
		return nil, errors.New("account routing is required")
	}
	base, err := NewAccountStore(routing.System(), secretKey)
	if err != nil {
		return nil, err
	}
	return &UserAccountStore{routing: routing, base: base}, nil
}

// local returns the account store of a user's database. Passwords stored there
// in the old format are upgraded the first time the database is used.
func (s *UserAccountStore) local(ctx context.Context, db *storage.DB) *AccountStore {
	store := &AccountStore{db: db, policyDB: s.routing.System(), aes: s.base.aes}
	store.securePasswordsOnce(ctx, db)
	return store
}

// WithUser/WithAccountForUser follow a centrally authenticated request identity.
// WithAccount resolves trusted worker IDs from the central directory. Callbacks
// must not retain the AccountStore or invoke network operations while leased.
func (s *UserAccountStore) WithUser(ctx context.Context, userID string, fn func(*AccountStore, *storage.DB) error) error {
	return s.routing.WithUser(ctx, userID, func(db *storage.DB) error { return fn(s.local(ctx, db), db) })
}

func (s *UserAccountStore) WithAccountForUser(ctx context.Context, userID, accountID string, fn func(*AccountStore, *storage.DB) error) error {
	return s.routing.WithAccountForUser(ctx, userID, accountID, func(db *storage.DB) error { return fn(s.local(ctx, db), db) })
}

func (s *UserAccountStore) WithAccount(ctx context.Context, accountID string, fn func(*AccountStore, *storage.DB, string) error) error {
	return s.routing.WithAccount(ctx, accountID, func(db *storage.DB, userID string) error { return fn(s.local(ctx, db), db, userID) })
}

// PendingAccountCreationError carries the durable reservation ID for recovery.
// A failed response does not mean the account row was rolled back across files.
type PendingAccountCreationError struct {
	AccountID string
	Err       error
}

func (e *PendingAccountCreationError) Error() string {
	return fmt.Sprintf("account %s creation remains pending: %v", e.AccountID, e.Err)
}

func (e *PendingAccountCreationError) Unwrap() error { return e.Err }

// Mailbox is a mailbox as a mail server knows it: an address, and the username
// that signs in to it on an IMAP or JMAP server.
type Mailbox struct {
	Address, Username, IMAPHost, JMAPSessionURL string
}

// mailboxOwnerReads is how many people's accounts MailboxOwner reads at once.
const mailboxOwnerReads = 4

// mailboxFound ends MailboxOwner's search: owner has the mailbox.
type mailboxFound struct{ owner string }

func (found mailboxFound) Error() string { return "user " + found.owner + " has the mailbox" }

// MailboxOwner is who has mailbox among their mail accounts, "" for nobody:
// one with its address, whatever its type, or one on its server with its
// username. People who are disabled count. It reads everyone's accounts, so
// it's for rare questions. Accounts that can't be read are an error.
func (s *UserAccountStore) MailboxOwner(ctx context.Context, mailbox Mailbox) (string, error) {
	owners, err := s.routing.AccountOwners(ctx)
	if err != nil {
		return "", err
	}
	// The first who has it, or whose accounts can't be read, ends the search.
	searchCtx, end := context.WithCancelCause(ctx)
	defer end(nil)
	var next atomic.Int64
	var group sync.WaitGroup
	for range min(mailboxOwnerReads, len(owners)) {
		group.Go(func() {
			for searchCtx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(owners) {
					return
				}
				if has, err := s.hasMailbox(searchCtx, owners[i], mailbox); err != nil {
					end(fmt.Errorf("read the accounts of user %s: %w", owners[i], err))
				} else if has {
					end(mailboxFound{owners[i]})
				}
			}
		})
	}
	group.Wait()
	err = context.Cause(searchCtx)
	var found mailboxFound
	if errors.As(err, &found) {
		return found.owner, nil
	}
	return "", err
}

func (s *UserAccountStore) hasMailbox(ctx context.Context, owner string, mailbox Mailbox) (has bool, err error) {
	err = s.routing.ReadAccountOwner(ctx, owner, func(db *storage.DB) error {
		return db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts
			WHERE COALESCE(is_deleting, 0) = 0 AND provider NOT IN ('dav', 'carddav', 'local') AND (
				TRIM(email_address) = ?1 COLLATE NOCASE
				OR (?2 <> '' AND TRIM(COALESCE(username, '')) = ?2 COLLATE NOCASE AND (
					(?3 <> '' AND TRIM(COALESCE(imap_host, '')) = ?3 COLLATE NOCASE)
					OR (?4 <> '' AND TRIM(COALESCE(jmap_session_url, '')) = ?4)))))`,
			strings.TrimSpace(mailbox.Address), strings.TrimSpace(mailbox.Username), strings.TrimSpace(mailbox.IMAPHost), strings.TrimSpace(mailbox.JMAPSessionURL)).Scan(&has)
	})
	if errors.Is(err, storage.ErrUserStoreOwner) {
		// Their deletion started meanwhile, which keeps their addresses out.
		return false, nil
	}
	return has, err
}

// MailAddresses are the addresses of userID's mail accounts, also when they're
// disabled.
func (s *UserAccountStore) MailAddresses(ctx context.Context, userID string) ([]string, error) {
	var addresses []string
	err := s.routing.ReadAccountOwner(ctx, userID, func(db *storage.DB) error {
		rows, err := db.Read().QueryContext(ctx, `SELECT DISTINCT email_address FROM accounts
			WHERE provider NOT IN ('dav', 'carddav', 'local') AND email_address <> '' ORDER BY email_address`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var address string
			if err := rows.Scan(&address); err != nil {
				return err
			}
			addresses = append(addresses, address)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("read the mail addresses of user %s: %w", userID, err)
	}
	return addresses, nil
}

func (s *UserAccountStore) CreateAccount(ctx context.Context, userID string, req *models.CreateAccountRequest) (*models.Account, error) {
	if req == nil {
		return nil, errors.New("account request is required")
	}
	// Validate transport policy before reserving an ID. Do not acquire another
	// user's cache slot while holding a lease: release validation before creation.
	copy := *req
	if err := s.WithUser(ctx, userID, func(local *AccountStore, _ *storage.DB) error {
		if err := local.prepareAccountCreation(ctx, userID, &copy); err != nil {
			return err
		}
		if err := local.checkMailAllowlist(ctx, userID, requestMailbox(&copy)); err != nil {
			return err
		}
		_, err := local.checkAccountLimit(ctx, userID)
		return err
	}); err != nil {
		return nil, err
	}
	entry, err := s.routing.ReserveAccount(ctx, userID)
	if err != nil {
		return nil, err
	}
	var account *models.Account
	err = s.routing.CompleteAccountCreation(ctx, userID, entry.AccountID, func(db *storage.DB) error {
		var err error
		account, err = s.local(ctx, db).createAccountWithID(ctx, userID, entry.AccountID, &copy, false)
		return err
	})
	if err != nil {
		return nil, &PendingAccountCreationError{AccountID: entry.AccountID, Err: err}
	}
	if account == nil {
		// A recovery operation can finish a reservation before this caller gets
		// its transition. Load the committed result instead of returning nil.
		err := s.WithAccountForUser(ctx, userID, entry.AccountID, func(local *AccountStore, _ *storage.DB) error {
			var err error
			account, err = local.GetAccountByIDForUser(ctx, userID, entry.AccountID)
			if err == nil && account == nil {
				return storage.ErrAccountRoute
			}
			return err
		})
		if err != nil {
			return nil, &PendingAccountCreationError{AccountID: entry.AccountID, Err: err}
		}
	}
	return account, nil
}

// CheckAccountLimit refuses another account for userID, with an
// AccountLimitError, when they already have as many as their policies
// allow.
func (s *UserAccountStore) CheckAccountLimit(ctx context.Context, userID string) error {
	return s.WithUser(ctx, userID, func(local *AccountStore, _ *storage.DB) error {
		_, err := local.checkAccountLimit(ctx, userID)
		return err
	})
}

// DeleteAccount drains routed callbacks and leaves durable retry state on any
// failure. cleanup must stop provider workers and remove blobs/central OAuth
// credentials without retaining a database lease. It is mandatory even when an
// earlier attempt already removed the local account row, and must be idempotent
// because retries/concurrent deletion requests can invoke it again.
func (s *UserAccountStore) DeleteAccount(ctx context.Context, userID, accountID string, cleanup func(context.Context, string) error) error {
	if cleanup == nil {
		return errors.New("external account cleanup is required")
	}
	if err := s.routing.BeginAccountDeletion(ctx, userID, accountID); err != nil {
		return err
	}
	if err := cleanup(ctx, accountID); err != nil {
		return err
	}
	return s.routing.CompleteAccountDeletion(ctx, userID, accountID, func(db *storage.DB) error {
		local := s.local(ctx, db)
		if err := local.MarkAccountDeleting(ctx, accountID); err != nil {
			return err
		}
		return local.DeleteAccount(ctx, accountID)
	})
}
