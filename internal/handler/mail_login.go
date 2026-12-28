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

// CheckMailLogin connects as the account's sync does: through its proxy, and
// only where the mail lists and the security exceptions allow.
func (a mailLoginAccounts) CheckMailLogin(ctx context.Context, login auth.MailLogin, password string) error {
	var cfg *models.AccountConfig
	err := a.h.userAccounts.WithAccountForUser(ctx, login.UserID, login.AccountID, func(local *config.AccountStore, _ *storage.DB) error {
		var err error
		cfg, err = local.GetConfig(ctx, login.AccountID)
		return err
	})
	if errors.Is(err, storage.ErrAccountRoute) || errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: it isn't there any more", auth.ErrMailLoginAccountChanged)
	}
	if err != nil {
		return err
	}
	if err := sameMailLogin(login, cfg); err != nil {
		return err
	}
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
