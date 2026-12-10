package handler

import (
	"context"
	"errors"
	"log"
	"sort"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mailSecurityExceptions lists every server exception any policy sets,
// each with the accounts that connect through its server.
func (h *Handler) mailSecurityExceptions(ctx context.Context) ([]models.MailSecurityException, error) {
	entries, err := policy.ServerExceptionEntries(ctx, h.mailAllowlistDB().Read())
	if err != nil {
		return nil, err
	}
	var items []models.MailSecurityException
	for _, kind := range []string{models.MailSecurityExceptionHTTPDiscovery, models.MailSecurityExceptionPlaintextTransport, models.MailSecurityExceptionPrivateTarget} {
		for _, entry := range entries[kind] {
			items = append(items, serverExceptionItem(kind, entry))
		}
	}
	if len(entries[models.MailSecurityExceptionPlaintextTransport])+len(entries[models.MailSecurityExceptionPrivateTarget]) == 0 {
		return items, nil
	}
	return h.withServerExceptionAccounts(ctx, items)
}

// withServerExceptionAccounts gives each exception the accounts that
// connect through its server: the central database's, or in managed mode
// each person's, read as an administrator's diagnostics.
func (h *Handler) withServerExceptionAccounts(ctx context.Context, items []models.MailSecurityException) ([]models.MailSecurityException, error) {
	match := func(account storage.DiagnosticTransportAccount) {
		for i := range items {
			if storage.MailSecurityExceptionUsedBy(items[i], account) {
				items[i].Accounts = append(items[i].Accounts, models.MailSecurityExceptionAccount{ID: account.ID, Email: account.Email})
			}
		}
	}
	if h.ownedMailbox == nil {
		accounts, err := h.db.TransportAccounts(ctx)
		if err != nil {
			return nil, err
		}
		for _, account := range accounts {
			match(account)
		}
		return items, nil
	}
	ctx, cancel := h.ownedAdminDiagnosticContext(ctx)
	defer cancel()
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		return nil, storage.ErrUserDiagnosticsAccess
	}
	actor := storage.DiagnosticsActor{ID: user.ID, AuthVersion: user.AuthVersion}
	if err := h.ownedMailbox.userStorage.ValidateDiagnosticsAdministrator(ctx, actor); err != nil {
		return nil, err
	}
	_, err := h.eachUserDiagnostic(ctx, "", storage.UserDiagnosticsTransports, func(_ context.Context, _ models.AdminWebmailUserOption, data storage.UserDiagnostics, _ storage.DiagnosticsActor) error {
		for _, account := range data.Transports {
			match(account)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range items {
		sort.SliceStable(items[i].Accounts, func(a, b int) bool {
			left, right := items[i].Accounts[a], items[i].Accounts[b]
			if strings.ToLower(left.Email) != strings.ToLower(right.Email) {
				return strings.ToLower(left.Email) < strings.ToLower(right.Email)
			}
			return left.ID < right.ID
		})
	}
	if err := h.ownedMailbox.userStorage.ValidateDiagnosticsAdministrator(ctx, actor); err != nil {
		return nil, err
	}
	return items, nil
}

// serverExceptionItem is a policy's exception entry as the exception lists
// show it. Its ID is the entry.
func serverExceptionItem(kind, entry string) models.MailSecurityException {
	item := models.MailSecurityException{ID: entry, Kind: kind, Host: entry}
	if kind != models.MailSecurityExceptionHTTPDiscovery {
		item.Protocol, item.Host, item.Port, _ = storage.ParseServerException(entry)
	}
	return item
}

// restartAccountsUsingServerException reconnects the accounts that connect
// through an exception's server after it was added or taken off, so each
// connects, or stops, as its owner's exceptions now say. A proxy on a
// private address can be anyone's, so every account reconnects.
func (h *Handler) restartAccountsUsingServerException(ctx context.Context, kind, entry string) {
	if h.syncer == nil && h.ownedMailbox == nil {
		return
	}
	item := serverExceptionItem(kind, entry)
	if kind == models.MailSecurityExceptionHTTPDiscovery {
		return
	}
	if kind == models.MailSecurityExceptionPrivateTarget && item.Protocol == "proxy" {
		h.reconnectAllAccounts(ctx)
		return
	}
	// The entry may be on no policy now, so the accounts are matched
	// against it alone.
	matched, err := h.withServerExceptionAccounts(ctx, []models.MailSecurityException{item})
	if err != nil {
		// Without the accounts, every account reconnects, so none keeps a
		// connection its owner may no longer make.
		log.Printf("mail security: list the accounts using %s: %v", entry, err)
		h.reconnectAllAccounts(ctx)
		return
	}
	for _, account := range matched[0].Accounts {
		if h.ownedMailbox != nil {
			if h.ownedMailbox.userIMAP != nil {
				if err := h.ownedMailbox.userIMAP.RestartAccount(ctx, account.ID); err != nil && !errors.Is(err, storage.ErrAccountRoute) {
					log.Printf("mail security: restart owned account %s: %v", account.ID, err)
				}
			}
			continue
		}
		h.closeBodyClient(account.ID)
		h.syncer.RestartAccount(account.ID)
	}
}

func (h *Handler) stopMailSecurityAccount(id string) {
	if h.ownedMailbox != nil {
		if h.ownedMailbox.userIMAP != nil {
			h.ownedMailbox.userIMAP.StopAccount(id)
		}
		return
	}
	h.closeBodyClient(id)
	if h.syncer != nil {
		h.syncer.StopAccount(id)
	}
}

func (h *Handler) validateMailSecurityAdministrator(ctx context.Context) error {
	if h.ownedMailbox == nil {
		return nil
	}
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		return storage.ErrUserDiagnosticsAccess
	}
	return h.ownedMailbox.userStorage.ValidateDiagnosticsAdministrator(ctx, storage.DiagnosticsActor{ID: user.ID, AuthVersion: user.AuthVersion})
}
