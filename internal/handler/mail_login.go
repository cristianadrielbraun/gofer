package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mailLoginAccounts checks the passwords people sign in with against their
// login accounts (auth.MailLoginAccounts), in each person's own database.
type mailLoginAccounts struct{ h *Handler }

// withAccount runs read in the account's own store. An account that isn't
// there any more is auth.ErrMailLoginAccountChanged.
func (a mailLoginAccounts) withAccount(ctx context.Context, userID, accountID string, read func(*config.AccountStore) error) error {
	err := a.h.userAccounts.WithAccountForUser(ctx, userID, accountID, func(local *config.AccountStore, _ *storage.DB) error {
		return read(local)
	})
	if errors.Is(err, storage.ErrAccountRoute) || errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: it isn't there any more", auth.ErrMailLoginAccountChanged)
	}
	return err
}

// ReadMailLogin takes an IMAP or JMAP account with a username and a saved
// password. One the mail lists don't let connect is their refusal
// (storage.MailAllowlistError).
func (a mailLoginAccounts) ReadMailLogin(ctx context.Context, userID, accountID string) (auth.MailLogin, error) {
	var login auth.MailLogin
	err := a.withAccount(ctx, userID, accountID, func(local *config.AccountStore) error {
		account, err := local.GetEditData(ctx, accountID)
		if err != nil {
			return err
		}
		if !mailLoginSuits(account.Provider, account.AuthMethod, account.Username, account.EmailAddress) {
			return auth.ErrMailLoginAccountUnsuitable
		}
		cfg, err := local.GetConfig(ctx, accountID)
		if err != nil {
			return err
		}
		if password, err := local.DecryptPassword(ctx, accountID); err != nil {
			return err
		} else if password == "" {
			return fmt.Errorf("%w: it has no saved password", auth.ErrMailLoginAccountUnsuitable)
		}
		login = auth.MailLogin{UserID: userID, AccountID: accountID, Address: strings.TrimSpace(account.EmailAddress), Provider: cfg.Provider, Username: cfg.Username}
		if cfg.Provider == providers.ProviderJMAP {
			login.JMAPSessionURL = cfg.JMAPSessionURL
		} else {
			login.IMAPHost, login.IMAPPort, login.IMAPTLSMode = cfg.IMAPHost, cfg.IMAPPort, cfg.IMAPTLSMode
		}
		return nil
	})
	if err != nil {
		return auth.MailLogin{}, err
	}
	return login, nil
}

// mailLoginSuits reports whether an account can sign its owner in: it's an
// IMAP or JMAP account with an address, whose server takes a username and a
// password. A JMAP account with an API token has no username.
func mailLoginSuits(provider, authMethod, username, address string) bool {
	return (provider == providers.ProviderIMAP || provider == providers.ProviderJMAP) && strings.EqualFold(strings.TrimSpace(authMethod), "plain") &&
		strings.TrimSpace(username) != "" && strings.Contains(address, "@")
}

// SameMailLogin reads the account whether or not the mail lists let it
// connect: a list can be changed back, so it's still the same login.
func (a mailLoginAccounts) SameMailLogin(ctx context.Context, login auth.MailLogin) error {
	return a.withAccount(ctx, login.UserID, login.AccountID, func(local *config.AccountStore) error {
		cfg, err := local.GetSettingsConfig(ctx, login.AccountID)
		if err != nil {
			return err
		}
		return sameMailLogin(login, cfg)
	})
}

// CheckSavedMailLogin tries the account's saved password.
func (a mailLoginAccounts) CheckSavedMailLogin(ctx context.Context, login auth.MailLogin) error {
	var password string
	if err := a.withAccount(ctx, login.UserID, login.AccountID, func(local *config.AccountStore) error {
		var err error
		password, err = local.DecryptPassword(ctx, login.AccountID)
		return err
	}); err != nil {
		return err
	}
	return a.CheckMailLogin(ctx, login, password)
}

// CheckMailLogin connects as the account's sync does: through its proxy, and
// only where the mail lists and the security exceptions allow.
func (a mailLoginAccounts) CheckMailLogin(ctx context.Context, login auth.MailLogin, password string) error {
	var cfg *models.AccountConfig
	if err := a.withAccount(ctx, login.UserID, login.AccountID, func(local *config.AccountStore) error {
		var err error
		if cfg, err = local.GetConfig(ctx, login.AccountID); err != nil {
			return err
		}
		return sameMailLogin(login, cfg)
	}); err != nil {
		return err
	}
	var err error
	if cfg.Provider == providers.ProviderJMAP {
		err = mail.TestJMAPLogin(ctx, cfg, password)
		if errors.Is(err, mail.ErrJMAPLoginRejected) || errors.Is(err, mail.ErrJMAPTokenRejected) {
			return fmt.Errorf("%w: %w", auth.ErrMailLoginRejected, err)
		}
		return err
	}
	err = imap.TestConnection(ctx, cfg, password)
	// A login the server limits, or doesn't answer in time, says nothing
	// about the password.
	if errors.Is(err, imap.ErrLoginRefused) && !errors.Is(err, imap.ErrLoginRateLimited) && ctx.Err() == nil {
		return fmt.Errorf("%w: %w", auth.ErrMailLoginRejected, err)
	}
	return err
}

// SaveMailLoginPassword saves password and starts the account's sync again
// when it's a new one.
func (a mailLoginAccounts) SaveMailLoginPassword(ctx context.Context, login auth.MailLogin, password string) error {
	changed, err := a.h.userAccounts.SaveAcceptedPassword(ctx, login.UserID, login.AccountID, password, func(cfg *models.AccountConfig) error {
		return sameMailLogin(login, cfg)
	})
	if err != nil || !changed {
		return err
	}
	if _, _, err := a.h.clearImportedMailMark(ctx, login.UserID, login.AccountID, &models.CreateAccountRequest{Password: password}); err != nil {
		log.Printf("routed account %s: turn on imported services: %v", login.AccountID, err)
	}
	if err := a.h.userStorage.WithAccountActivityForUser(ctx, login.UserID, login.AccountID, func() error {
		return a.h.userAccountHooks.Updated(ctx, login.AccountID)
	}); err != nil {
		return fmt.Errorf("start its sync again: %w", err)
	}
	return nil
}

// anyMailLogin reports whether someone here signs in with a mail account, so
// the sign-in pages ask for an address too.
func (h *Handler) anyMailLogin(ctx context.Context) bool {
	found, err := h.auth.AnyMailLogin(ctx)
	if err != nil {
		log.Printf("check whether anyone signs in with a mail account: %v", err)
	}
	return found
}

// sameMailLogin is ErrMailLoginAccountChanged unless the account still signs
// in to the server login was turned on for, with the same username and
// encryption. Its password must not go anywhere else.
func sameMailLogin(login auth.MailLogin, cfg *models.AccountConfig) error {
	same := cfg.Provider == login.Provider && cfg.Username == login.Username && strings.EqualFold(cfg.AuthMethod, "plain")
	if login.Provider == providers.ProviderJMAP {
		same = same && cfg.JMAPSessionURL == login.JMAPSessionURL
	} else {
		same = same && config.SameServerHost(cfg.IMAPHost, login.IMAPHost) && cfg.IMAPPort == login.IMAPPort && cfg.IMAPTLSMode == login.IMAPTLSMode
	}
	if !same {
		return fmt.Errorf("%w: its server or username is another one now", auth.ErrMailLoginAccountChanged)
	}
	return nil
}
