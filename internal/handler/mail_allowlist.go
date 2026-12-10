package handler

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// mailAllowlistDB is the central database holding the allowed mail lists:
// the routed handler's own, which request-local handlers don't have.
func (h *Handler) mailAllowlistDB() *storage.DB {
	if h.userStorage != nil {
		return h.userStorage.System()
	}
	return h.db
}

// mailAllowlist returns the allowed mail lists as they apply to the person
// making the request, or in full when nobody is signed in.
func (h *Handler) mailAllowlist(ctx context.Context) (storage.MailAllowlist, error) {
	list, err := policy.MailAllowlistForUser(ctx, h.mailAllowlistDB(), mailAllowlistOwner(ctx))
	if err != nil {
		return storage.MailAllowlist{}, fmt.Errorf("check allowed mail lists: %w", err)
	}
	return list, nil
}

// serverExceptions returns the server exceptions as they apply to the
// person making the request, or the Default policy's when nobody is signed
// in.
func (h *Handler) serverExceptions(ctx context.Context) (policy.ServerExceptions, error) {
	exceptions, err := policy.ServerExceptionsForUser(ctx, h.mailAllowlistDB(), mailAllowlistOwner(ctx))
	if err != nil {
		return policy.ServerExceptions{}, fmt.Errorf("check server exceptions: %w", err)
	}
	return exceptions, nil
}

// checkMailServer refuses a server the person making the request may not
// connect to.
func (h *Handler) checkMailServer(ctx context.Context, host string) error {
	list, err := h.mailAllowlist(ctx)
	if err != nil {
		return err
	}
	return list.CheckServer(host)
}

// checkAccountLimit refuses another account for owner, with a
// config.AccountLimitError, when they have as many as their policies allow.
func (h *Handler) checkAccountLimit(ctx context.Context, owner string) error {
	if h.userAccounts != nil {
		return h.userAccounts.CheckAccountLimit(ctx, owner)
	}
	return h.accountStore.CheckAccountLimit(ctx, owner)
}

// checkTypeAllowed refuses, with a storage.MailAllowlistError, a type of
// account the person making the request may not have, by its provider
// name; an empty one is IMAP.
func (h *Handler) checkTypeAllowed(ctx context.Context, provider string) error {
	list, err := h.mailAllowlist(ctx)
	if err != nil {
		return err
	}
	return list.CheckType(provider)
}

// checkNewAccount refuses an account the person making the request
// couldn't add: of a type they may not have, or past the most accounts
// they may have. It's checked before anything is looked up for the
// account, as a JMAP server is.
func (h *Handler) checkNewAccount(ctx context.Context, provider string) error {
	if err := h.checkTypeAllowed(ctx, provider); err != nil {
		return err
	}
	return h.checkAccountLimit(ctx, h.userID(ctx))
}

// checkAccountType refuses, with a storage.MailAllowlistError, an account
// of owner's whose type their policies no longer allow, so its calendars
// and contacts stop with its mail. Nothing is read while every type is
// allowed.
func (h *Handler) checkAccountType(ctx context.Context, owner, accountID string) error {
	list, err := policy.MailAllowlistForUser(ctx, h.mailAllowlistDB(), owner)
	if err != nil || !list.TypesLimited() {
		return err
	}
	var provider string
	err = h.userAccounts.WithAccountForUser(ctx, owner, accountID, func(_ *config.AccountStore, db *storage.DB) error {
		return db.Read().QueryRowContext(ctx, `SELECT provider FROM accounts WHERE id = ?`, accountID).Scan(&provider)
	})
	if err != nil {
		return fmt.Errorf("read the account's type: %w", err)
	}
	return list.CheckType(provider)
}

// accountAdding is what owner's policies let them add on the Accounts tab,
// given their accounts: the types allowed, the most accounts they may
// have, and how many of theirs count toward it. When that can't be worked
// out, every type is offered with no limit, and the server refuses what
// isn't allowed when it's added.
func (h *Handler) accountAdding(ctx context.Context, owner string, accounts []models.Account) views.AccountAdding {
	list, err := policy.MailAllowlistForUser(ctx, h.mailAllowlistDB(), owner)
	if err != nil {
		log.Printf("work out the accounts someone may add: %v", err)
		return views.AccountAdding{}
	}
	limit, err := policy.MaxAccountsForUser(ctx, h.mailAllowlistDB(), owner)
	if err != nil {
		log.Printf("work out the accounts someone may add: %v", err)
		return views.AccountAdding{}
	}
	adding := views.AccountAdding{Types: list.Types, Limit: limit}
	for _, account := range accounts {
		if account.Provider != providers.ProviderLocal && !account.IsDeleting {
			adding.Count++
		}
	}
	return adding
}

type mailAllowlistOwnerKey struct{}

// withMailAllowlistOwner marks work done for a person outside one of their
// requests, so CalDAV and CardDAV connections apply that person's lists.
func withMailAllowlistOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, mailAllowlistOwnerKey{}, owner)
}

// mailAllowlistOwner is the person a connection is made for: the one marked
// on the context, or else the one signed in.
func mailAllowlistOwner(ctx context.Context) string {
	if owner, ok := ctx.Value(mailAllowlistOwnerKey{}).(string); ok && owner != "" {
		return owner
	}
	if user := auth.GetCurrentUser(ctx); user != nil {
		return user.ID
	}
	return ""
}

// davServerAllowed reports whether the allowed mail lists let a CalDAV or
// CardDAV request go to host. A connection made for nobody in particular is
// held to the lists in full.
func davServerAllowed(db *storage.DB) func(context.Context, string) error {
	return func(ctx context.Context, host string) error {
		list, err := policy.MailAllowlistForUser(ctx, db, mailAllowlistOwner(ctx))
		if err != nil {
			log.Printf("check allowed mail lists for DAV server %s: %v", host, err)
			return errors.New("Gofer could not check the allowed mail servers")
		}
		return list.CheckServer(host)
	}
}
