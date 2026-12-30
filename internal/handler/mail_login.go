package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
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
		login, err = currentMailLogin(auth.MailLogin{UserID: userID, AccountID: accountID, Address: strings.TrimSpace(account.EmailAddress)}, cfg)
		return err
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

// CurrentMailLogin reads the account whether or not the mail lists let it
// connect: a list can be changed back, so it's still the same login.
func (a mailLoginAccounts) CurrentMailLogin(ctx context.Context, login auth.MailLogin) (auth.MailLogin, error) {
	var current auth.MailLogin
	err := a.withAccount(ctx, login.UserID, login.AccountID, func(local *config.AccountStore) error {
		cfg, err := local.GetSettingsConfig(ctx, login.AccountID)
		if err != nil {
			return err
		}
		current, err = currentMailLogin(login, cfg)
		return err
	})
	return current, err
}

// currentMailLogin is login with the server and username cfg has, or
// auth.ErrMailLoginAccountChanged when cfg doesn't sign in with a username and
// a password.
func currentMailLogin(login auth.MailLogin, cfg *models.AccountConfig) (auth.MailLogin, error) {
	if !mailLoginSuits(cfg.Provider, cfg.AuthMethod, cfg.Username, login.Address) {
		return auth.MailLogin{}, fmt.Errorf("%w: it doesn't sign in with a username and a password now", auth.ErrMailLoginAccountChanged)
	}
	current := auth.MailLogin{UserID: login.UserID, AccountID: login.AccountID, Address: login.Address, Provider: cfg.Provider, Username: cfg.Username}
	if cfg.Provider == providers.ProviderJMAP {
		current.JMAPSessionURL = cfg.JMAPSessionURL
	} else {
		current.IMAPHost, current.IMAPPort, current.IMAPTLSMode = cfg.IMAPHost, cfg.IMAPPort, cfg.IMAPTLSMode
	}
	return current, nil
}

// newMailLoginContext is ctx for connecting as userID's accounts do: held to
// their mail lists and security exceptions, through the proxy a new account of
// theirs starts with. For someone who isn't a person here yet, userID is
// policy.NewPerson, and they're held to what will apply to them.
func (a mailLoginAccounts) newMailLoginContext(ctx context.Context, userID string) (context.Context, error) {
	return a.h.proxyChoiceContext(withMailAllowlistOwner(ctx, userID), userID, "")
}

// CheckNewMailLogin signs in to the approved server as adding the account by
// hand does. The person needs no account, nor to be active.
func (a mailLoginAccounts) CheckNewMailLogin(ctx context.Context, login auth.NewMailLogin, password string) (auth.MailLogin, error) {
	server := login.Server
	found := auth.MailLogin{UserID: login.UserID, Address: login.Address, Provider: server.Provider, Username: server.Username(login.Address)}
	ctx, err := a.newMailLoginContext(ctx, login.UserID)
	if err != nil {
		return auth.MailLogin{}, err
	}
	if server.Provider == providers.ProviderJMAP {
		found.JMAPSessionURL, _, err = mail.DiscoverJMAPSession(ctx, []string{server.JMAPSessionURL}, found.Username, password, a.h.jmapEndpointPolicy)
		return found, jmapMailLoginError(err)
	}
	cfg := &models.AccountConfig{
		Provider: server.Provider, AuthMethod: "plain", Username: found.Username,
		IMAPHost: server.IMAPHost, IMAPPort: server.IMAPPort, IMAPTLSMode: server.IMAPTLSMode, Proxy: netguard.ProxyFrom(ctx),
	}
	if err := a.h.prepareNewAccountTransport(ctx, "imap", cfg, server.IMAPTLSMode); err != nil {
		return auth.MailLogin{}, err
	}
	found.IMAPHost, found.IMAPPort, found.IMAPTLSMode = cfg.IMAPHost, cfg.IMAPPort, cfg.IMAPTLSMode
	return found, imapMailLoginError(ctx, imap.TestConnection(ctx, cfg, password))
}

// jmapMailLoginError is err, as auth.ErrMailLoginRejected when a JMAP server
// refused the password.
func jmapMailLoginError(err error) error {
	if errors.Is(err, mail.ErrJMAPLoginRejected) || errors.Is(err, mail.ErrJMAPTokenRejected) {
		return fmt.Errorf("%w: %w", auth.ErrMailLoginRejected, err)
	}
	return err
}

// imapMailLoginError is err, as auth.ErrMailLoginRejected when an IMAP server
// refused the password. A login the server limits, or doesn't answer in time,
// says nothing about the password.
func imapMailLoginError(ctx context.Context, err error) error {
	if errors.Is(err, imap.ErrLoginRefused) && !errors.Is(err, imap.ErrLoginRateLimited) && ctx.Err() == nil {
		return fmt.Errorf("%w: %w", auth.ErrMailLoginRejected, err)
	}
	return err
}

// CreateMailLoginAccount adds the account as the person would by hand, with
// only its mail: contacts and calendars stay theirs to add. An account a
// first sign-in left behind, or that they had, is taken as it is.
func (a mailLoginAccounts) CreateMailLoginAccount(ctx context.Context, login auth.NewMailLogin, found auth.MailLogin, password string) (auth.MailLogin, error) {
	ctx, err := a.newMailLoginContext(ctx, login.UserID)
	if err != nil {
		return auth.MailLogin{}, err
	}
	req := &models.CreateAccountRequest{
		Provider: found.Provider, AuthMethod: "plain", DisplayName: login.Address, SenderName: login.Name, EmailAddress: login.Address,
		Username: found.Username, Password: password, JMAPSessionURL: found.JMAPSessionURL,
	}
	if found.Provider == providers.ProviderIMAP {
		req.IMAPHost, req.IMAPPort, req.IMAPTLSMode = found.IMAPHost, found.IMAPPort, found.IMAPTLSMode
		req.SMTPHost, req.SMTPPort, req.SMTPTLSMode = login.Server.SMTPHost, login.Server.SMTPPort, login.Server.SMTPTLSMode
	}
	var accountID string
	if err := a.h.userAccounts.WithUser(ctx, login.UserID, func(local *config.AccountStore, _ *storage.DB) error {
		accountID, _, err = local.ConnectedMailbox(ctx, login.UserID, req)
		return err
	}); err != nil {
		return auth.MailLogin{}, err
	}
	if accountID == "" {
		account, err := a.h.userAccounts.CreateAccount(ctx, login.UserID, req)
		if err != nil {
			return auth.MailLogin{}, err
		}
		accountID = account.ID
	} else if err := a.h.userStorage.CompleteAccountCreation(ctx, login.UserID, accountID, nil); err != nil {
		// Gofer may have stopped while it was being added.
		return auth.MailLogin{}, err
	}
	// They sign in either way: an account whose sync didn't start gets it
	// with the next start of Gofer, or when it's changed.
	if err := a.h.userStorage.WithAccountActivityForUser(ctx, login.UserID, accountID, func() error {
		return a.h.userAccountHooks.Created(ctx, accountID)
	}); err != nil {
		log.Printf("routed account %s created at a first sign-in but worker start failed: %v", accountID, err)
	}
	return a.CurrentMailLogin(ctx, auth.MailLogin{UserID: login.UserID, AccountID: accountID, Address: login.Address})
}

// MailboxOwner looks in everyone's accounts, which only a new person's first
// sign-in asks for.
func (a mailLoginAccounts) MailboxOwner(ctx context.Context, found auth.MailLogin) (string, error) {
	return a.h.userAccounts.MailboxOwner(ctx, config.Mailbox{
		Address: found.Address, Username: found.Username, IMAPHost: found.IMAPHost, JMAPSessionURL: found.JMAPSessionURL,
	})
}

func (a mailLoginAccounts) MailAddresses(ctx context.Context, userID string) ([]string, error) {
	return a.h.userAccounts.MailAddresses(ctx, userID)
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
	if cfg.Provider == providers.ProviderJMAP {
		return jmapMailLoginError(mail.TestJMAPLogin(ctx, cfg, password))
	}
	return imapMailLoginError(ctx, imap.TestConnection(ctx, cfg, password))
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

// sameMailLogin is ErrMailLoginAccountChanged unless the account signs in to
// login's server, with the same username and encryption. Its password must
// not go anywhere else.
func sameMailLogin(login auth.MailLogin, cfg *models.AccountConfig) error {
	current, err := currentMailLogin(login, cfg)
	if err == nil && !current.SameServer(login) {
		err = fmt.Errorf("%w: its server or username is another one now", auth.ErrMailLoginAccountChanged)
	}
	return err
}

// ownMailLogin is the account a person signs in to Gofer with, for their own
// settings, and the accounts they could choose for it. It's empty when their
// policies don't let them sign in with one.
type ownMailLogin struct {
	// accountID is "" when they have none.
	accountID string
	models.AccountMailLogin
	// offered are the accounts on the servers approved for their addresses.
	offered []string
}

// ownMailLogin leaves out what it can't read: the settings work without it,
// and deleting or changing the account checks again.
func (h *Handler) ownMailLogin(ctx context.Context, owner string) ownMailLogin {
	if h.auth == nil || !h.auth.HasMailLogin() {
		return ownMailLogin{}
	}
	found, err := h.readOwnMailLogin(ctx, owner)
	if err != nil {
		log.Printf("read the login account of %s for their settings: %v", owner, err)
		return ownMailLogin{}
	}
	return found
}

func (h *Handler) readOwnMailLogin(ctx context.Context, owner string) (ownMailLogin, error) {
	if allowed, err := h.auth.MailLoginAllowed(ctx, owner); err != nil || !allowed {
		return ownMailLogin{}, err
	}
	offered, err := h.offeredMailLogins(ctx, owner)
	if err != nil {
		return ownMailLogin{}, err
	}
	login, err := h.auth.MailLoginOf(ctx, owner)
	if err != nil || login == nil {
		return ownMailLogin{offered: offered}, err
	}
	found := ownMailLogin{accountID: login.AccountID, AccountMailLogin: models.AccountMailLogin{Address: login.Address}, offered: offered}
	accounts := mailLoginAccounts{h}
	if current, err := accounts.CurrentMailLogin(ctx, login.MailLogin); err == nil {
		approved, err := h.auth.MailLoginServerFor(ctx, login.Address)
		if err != nil {
			return ownMailLogin{}, err
		}
		if approved != nil && !approved.Has(current) {
			found.ApprovedServer = approved.Server()
		}
	} else if !errors.Is(err, auth.ErrMailLoginAccountChanged) {
		return ownMailLogin{}, err
	}
	err = h.auth.CheckMailLoginUnchanged(ctx, login.MailLogin)
	if errors.Is(err, auth.ErrMailLoginAccountChanged) {
		found.Changed = true
		return found, nil
	}
	if err != nil {
		return ownMailLogin{}, err
	}
	spare, err := h.auth.CanSpareMailLogin(ctx, owner)
	if err != nil {
		return ownMailLogin{}, err
	}
	found.OnlyWay = !spare
	return found, nil
}

// offeredMailLogins are the accounts owner can choose to sign in with, by
// what is saved about them: no mail server is asked.
func (h *Handler) offeredMailLogins(ctx context.Context, owner string) ([]string, error) {
	servers, err := h.auth.MailLoginServers(ctx)
	if err != nil || len(servers) == 0 {
		return nil, err
	}
	var mailboxes []storage.AdminMailbox
	if err := h.userAccounts.WithUser(ctx, owner, func(_ *config.AccountStore, db *storage.DB) error {
		var err error
		mailboxes, err = db.ListAdminMailboxes(ctx, owner)
		return err
	}); err != nil {
		return nil, fmt.Errorf("list the accounts they could sign in with: %w", err)
	}
	var offered []string
	for _, mailbox := range mailboxes {
		login, err := adminMailboxLogin(auth.MailLogin{UserID: owner, AccountID: mailbox.ID, Address: strings.TrimSpace(mailbox.Email)}, mailbox)
		if err != nil || !mailbox.SavedPassword {
			// It can't sign anyone in.
			continue
		}
		if slices.ContainsFunc(servers, func(server auth.MailLoginServer) bool { return server.Has(login) }) {
			offered = append(offered, mailbox.ID)
		}
	}
	return offered, nil
}

// mark says on accounts which one is the login account, and which ones could
// be. One that signs them in already isn't offered again.
func (login ownMailLogin) mark(accounts []models.Account) {
	for i := range accounts {
		isLogin := login.accountID != "" && accounts[i].ID == login.accountID
		if isLogin {
			accounts[i].MailLogin = login.AccountMailLogin
		}
		accounts[i].MailLogin.Offered = (!isLogin || login.Changed) && slices.Contains(login.offered, accounts[i].ID)
	}
}

// checkOwnMailLoginChange is auth.ErrLastAuthenticator when what req changes
// would end the owner's only way to sign in: the login account's server or
// username. A new password or address changes nothing about signing in.
func (h *Handler) checkOwnMailLoginChange(ctx context.Context, owner, accountID string, req *models.CreateAccountRequest) error {
	if h.auth == nil || !h.auth.HasMailLogin() {
		return nil
	}
	login, err := h.auth.MailLoginOf(ctx, owner)
	if err != nil || login == nil || login.AccountID != accountID {
		return err
	}
	var cfg *models.AccountConfig
	if err := (mailLoginAccounts{h}).withAccount(ctx, owner, accountID, func(local *config.AccountStore) error {
		var err error
		cfg, err = local.GetSettingsConfig(ctx, accountID)
		return err
	}); errors.Is(err, auth.ErrMailLoginAccountChanged) {
		// It's gone, which saving the change says.
		return nil
	} else if err != nil {
		return err
	}
	if err := h.checkMailLoginKept(ctx, login.MailLogin, cfg); errors.Is(err, auth.ErrMailLoginAccountChanged) {
		// It doesn't sign them in as it is.
		return nil
	} else if err != nil {
		return err
	}
	changed := *cfg
	if req.Username != "" {
		changed.Username = req.Username
	}
	if req.JMAPSessionURL != "" {
		changed.JMAPSessionURL = req.JMAPSessionURL
	}
	if req.IMAPHost != "" {
		changed.IMAPHost = req.IMAPHost
	}
	if req.IMAPPort != 0 {
		changed.IMAPPort = req.IMAPPort
	}
	if req.IMAPTLSMode != "" {
		changed.IMAPTLSMode = strings.ToLower(strings.TrimSpace(req.IMAPTLSMode))
	}
	if err := h.checkMailLoginKept(ctx, login.MailLogin, &changed); !errors.Is(err, auth.ErrMailLoginAccountChanged) {
		return err
	}
	if spare, err := h.auth.CanSpareMailLogin(ctx, owner); err != nil {
		return err
	} else if !spare {
		return auth.ErrLastAuthenticator
	}
	return nil
}

// checkMailLoginKept is auth.ErrMailLoginAccountChanged when the account, set
// up as cfg says, doesn't sign login's owner in.
func (h *Handler) checkMailLoginKept(ctx context.Context, login auth.MailLogin, cfg *models.AccountConfig) error {
	current, err := currentMailLogin(login, cfg)
	if err != nil {
		return err
	}
	return h.auth.CheckMailLoginKept(ctx, login, current)
}

// removeOwnMailLogin ends signing in with an account its owner is deleting.
// It's auth.ErrLastAuthenticator when they have no other way in.
func (h *Handler) removeOwnMailLogin(ctx context.Context, owner, accountID string) error {
	if h.auth == nil || !h.auth.HasMailLogin() {
		return nil
	}
	sessionID := ""
	if session := auth.GetCurrentSession(ctx); session != nil {
		sessionID = session.ID
	}
	return h.auth.RemoveOwnMailLogin(ctx, owner, accountID, sessionID)
}
