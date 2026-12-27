package config

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	mailtransport "github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/google/uuid"
)

type AccountStore struct {
	db *storage.DB
	// Account configuration is local; transport exceptions are instance policy.
	policyDB *storage.DB
	aes      cipher.AEAD
}

const accountDeletionBatchSize int64 = 5000

var ErrMailboxExists = errors.New("mailbox already exists for this user")

// ErrPasswordForNewServer refuses a change that would make Gofer sign in to a
// server with a password saved for another one. Whoever makes the change
// has to know the password, so a stolen session or an MCP client can't send
// it to a server of theirs.
var ErrPasswordForNewServer = errors.New("Enter the password again to sign in to a different server.")

// ErrOAuthServersFixed refuses a change of server for an account that signs in
// with Google or Microsoft: its sign-in is only for their own servers.
var ErrOAuthServersFixed = errors.New("The servers of an account that signs in with Google or Microsoft can't be changed.")

// ErrAccountTypeFixed refuses an update that would turn an account into one of
// another type, such as an IMAP account into JMAP. Its saved password and
// servers belong to the type it has.
var ErrAccountTypeFixed = errors.New("this account connection method is not available yet")

// SavedServers are the servers an account's saved passwords were entered for,
// the account's type, and which of those passwords there are.
type SavedServers struct {
	Provider                                         string
	IMAPHost, SMTPHost, SMTPUsername, JMAPSessionURL string
	// OAuth is set for an account that signs in with Google or Microsoft.
	OAuth                        bool
	HasPassword, HasSMTPPassword bool
}

// CheckSavedPasswordServers refuses req when it would send a saved password to
// a server the password wasn't saved for. A password left blank keeps the
// saved one, so a new IMAP or JMAP server needs Password, and a new SMTP
// server the password sending signs in with: SmtpPassword when sending has a
// login of its own, Password otherwise. Only host names count, since a
// different port, security or username still signs in to the same server; a
// server left empty in req is the saved one. An account that signs in with
// Google or Microsoft can't change its servers at all.
func CheckSavedPasswordServers(saved SavedServers, req *models.CreateAccountRequest) error {
	imapMoved := movedServerHost(req.IMAPHost, saved.IMAPHost)
	smtpMoved := movedServerHost(req.SMTPHost, saved.SMTPHost)
	if saved.OAuth {
		if imapMoved || smtpMoved {
			return ErrOAuthServersFixed
		}
		return nil
	}
	if !saved.HasPassword && !saved.HasSMTPPassword {
		return nil
	}
	jmapMoved := strings.TrimSpace(req.JMAPSessionURL) != "" && !SameServerHost(ServerURLHost(req.JMAPSessionURL), ServerURLHost(saved.JMAPSessionURL))
	if (imapMoved || jmapMoved) && req.Password == "" {
		return ErrPasswordForNewServer
	}
	if smtpMoved {
		smtpPassword := req.Password
		if strings.TrimSpace(req.SmtpUsername) != "" || strings.TrimSpace(saved.SMTPUsername) != "" {
			smtpPassword = req.SmtpPassword
		}
		if smtpPassword == "" {
			return ErrPasswordForNewServer
		}
	}
	return nil
}

// movedServerHost reports whether given names a server other than saved; an
// empty given keeps the saved server.
func movedServerHost(given, saved string) bool {
	return strings.TrimSpace(given) != "" && !SameServerHost(given, saved)
}

// SameServerHost reports whether two host names name the same server,
// ignoring case, spaces, brackets around an IPv6 address and a trailing dot.
// An empty name is no server, so it matches nothing.
func SameServerHost(a, b string) bool {
	clean := func(host string) string {
		host = strings.TrimSpace(host)
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		return strings.ToLower(strings.TrimSuffix(host, "."))
	}
	a, b = clean(a), clean(b)
	return a != "" && a == b
}

// ServerURLHost returns the host name in a server URL, or in a host name with
// an optional port and path but no scheme, "" when there is none.
func ServerURLHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// SavedPasswordServers reads the servers an account's saved passwords were
// entered for. An account that isn't there, or is being deleted, is
// sql.ErrNoRows.
func (s *AccountStore) SavedPasswordServers(ctx context.Context, accountID string) (SavedServers, error) {
	var saved SavedServers
	var authMethod string
	err := s.db.Read().QueryRowContext(ctx, `
		SELECT provider, COALESCE(imap_host, ''), COALESCE(smtp_host, ''), COALESCE(smtp_username, ''), COALESCE(jmap_session_url, ''),
			COALESCE(auth_method, ''), COALESCE(LENGTH(encrypted_password), 0) > 0, COALESCE(LENGTH(encrypted_smtp_password), 0) > 0
		FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 0`, accountID).Scan(
		&saved.Provider, &saved.IMAPHost, &saved.SMTPHost, &saved.SMTPUsername, &saved.JMAPSessionURL,
		&authMethod, &saved.HasPassword, &saved.HasSMTPPassword)
	if err != nil {
		return SavedServers{}, err
	}
	saved.OAuth = authMethod == "oauth2"
	return saved, nil
}

// changesAccountType reports whether req names another type than the saved
// account's; no type in req keeps the saved one. A Gmail account from before
// Gofer had a type for it, IMAP with a Google sign-in, may become one when it
// is reconnected.
func changesAccountType(saved SavedServers, req *models.CreateAccountRequest) bool {
	wanted, current := strings.TrimSpace(req.Provider), strings.TrimSpace(saved.Provider)
	if wanted == "" || strings.EqualFold(wanted, current) {
		return false
	}
	return !(saved.OAuth && req.AuthMethod == "oauth2" &&
		strings.EqualFold(current, providers.ProviderIMAP) && strings.EqualFold(wanted, providers.ProviderGmail) &&
		SameServerHost(saved.IMAPHost, providers.GmailIMAPHost))
}

type AccountDeletionProgress struct {
	Step                  string
	RowsAffected          int64
	TotalStepRowsAffected int64
}

func NewAccountStore(db *storage.DB, secretKey []byte) (*AccountStore, error) {
	block, err := aes.NewCipher(secretKey)
	if err != nil {
		return nil, fmt.Errorf("create aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create gcm: %w", err)
	}
	return &AccountStore{db: db, policyDB: db, aes: gcm}, nil
}

func (s *AccountStore) DecryptPassword(ctx context.Context, accountID string) (string, error) {
	var userID string
	var encrypted []byte
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT user_id, encrypted_password FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 0`, accountID,
	).Scan(&userID, &encrypted)
	if err != nil {
		return "", fmt.Errorf("query password: %w", err)
	}
	if encrypted == nil {
		return "", nil
	}
	return s.decryptPassword(userID, accountID, passwordKindIMAP, encrypted)
}

func (s *AccountStore) DecryptSmtpPassword(ctx context.Context, accountID string) (string, error) {
	var userID string
	var encrypted []byte
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT user_id, encrypted_smtp_password FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 0`, accountID,
	).Scan(&userID, &encrypted)
	if err != nil {
		return "", fmt.Errorf("query smtp password: %w", err)
	}
	if encrypted == nil {
		return "", nil
	}
	return s.decryptPassword(userID, accountID, passwordKindSMTP, encrypted)
}

func (s *AccountStore) GetConfig(ctx context.Context, accountID string) (*models.AccountConfig, error) {
	return s.getConfig(ctx, accountID, true)
}

// GetSettingsConfig is GetConfig for deciding which settings an account has.
// It also returns a mailbox the allowed mail lists don't let connect, so its
// settings can still be saved.
func (s *AccountStore) GetSettingsConfig(ctx context.Context, accountID string) (*models.AccountConfig, error) {
	return s.getConfig(ctx, accountID, false)
}

func (s *AccountStore) getConfig(ctx context.Context, accountID string, checkAllowlist bool) (*models.AccountConfig, error) {
	var cfg models.AccountConfig
	cfg.AccountID = accountID
	var owner sql.NullString
	var email, proxyID string
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT provider, provider_account_id,
		        imap_host, imap_port, imap_tls_mode,
		        smtp_host, smtp_port, smtp_tls_mode,
		        username, auth_method, smtp_username, jmap_session_url,
		        user_id, email_address, proxy_id
		 FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 0`, accountID,
	).Scan(&cfg.Provider, &cfg.ProviderAccountID,
		&cfg.IMAPHost, &cfg.IMAPPort, &cfg.IMAPTLSMode,
		&cfg.SMTPHost, &cfg.SMTPPort, &cfg.SMTPTLSMode,
		&cfg.Username, &cfg.AuthMethod, &cfg.SmtpUsername, &cfg.JMAPSessionURL,
		&owner, &email, &proxyID)
	if err != nil {
		return nil, fmt.Errorf("query account config: %w", err)
	}
	// A mailbox the allowed mail lists stopped letting in doesn't connect,
	// and only a connection needs its proxy: settings can still be read
	// when the proxy can't.
	if checkAllowlist {
		if cfg.Proxy, err = s.ResolveProxyChoice(ctx, owner.String, proxyID); err != nil {
			return nil, fmt.Errorf("account %s: %w", accountID, err)
		}
		if err := s.checkMailAllowlist(ctx, owner.String, storage.MailAllowlistMailbox{Provider: cfg.Provider, Email: email, Username: cfg.Username,
			IMAPHost: cfg.IMAPHost, SMTPHost: cfg.SMTPHost, JMAPSessionURL: cfg.JMAPSessionURL}); err != nil {
			return nil, err
		}
	}
	if accountProviderKeepsMailTransports(cfg.Provider) {
		cfg.IMAPAllowPlaintext, err = policy.PlaintextTransportAllowed(ctx, s.policyDB, owner.String, "imap", cfg.IMAPHost, cfg.IMAPPort)
		if err != nil {
			return nil, fmt.Errorf("account %s: check IMAP security exception: %w", accountID, err)
		}
		cfg.IMAPTLSMode, err = mailtransport.RequireTLSModeWithPlaintext("IMAP", cfg.IMAPTLSMode, cfg.IMAPAllowPlaintext)
		if err != nil {
			return nil, fmt.Errorf("account %s: %w", accountID, err)
		}
		cfg.SMTPAllowPlaintext, err = policy.PlaintextTransportAllowed(ctx, s.policyDB, owner.String, "smtp", cfg.SMTPHost, cfg.SMTPPort)
		if err != nil {
			return nil, fmt.Errorf("account %s: check SMTP security exception: %w", accountID, err)
		}
		cfg.SMTPTLSMode, err = mailtransport.RequireTLSModeWithPlaintext("SMTP", cfg.SMTPTLSMode, cfg.SMTPAllowPlaintext)
		if err != nil {
			return nil, fmt.Errorf("account %s: %w", accountID, err)
		}
		if (cfg.IMAPTLSMode == mailtransport.TLSModePlaintext || cfg.SMTPTLSMode == mailtransport.TLSModePlaintext) && !strings.EqualFold(strings.TrimSpace(cfg.AuthMethod), "plain") {
			return nil, fmt.Errorf("account %s: OAuth authentication is not allowed over a plaintext connection", accountID)
		}
		cfg.IMAPAllowPrivate, err = policy.PrivateTargetAllowed(ctx, s.policyDB, owner.String, "imap", cfg.IMAPHost, cfg.IMAPPort)
		if err != nil {
			return nil, fmt.Errorf("account %s: check IMAP private target exception: %w", accountID, err)
		}
		cfg.SMTPAllowPrivate, err = policy.PrivateTargetAllowed(ctx, s.policyDB, owner.String, "smtp", cfg.SMTPHost, cfg.SMTPPort)
		if err != nil {
			return nil, fmt.Errorf("account %s: check SMTP private target exception: %w", accountID, err)
		}
		if cfg.Provider == providers.ProviderGmail {
			cfg.IMAPAllowPrivate = cfg.IMAPAllowPrivate || providers.GmailServer(cfg.IMAPHost, cfg.IMAPPort)
			cfg.SMTPAllowPrivate = cfg.SMTPAllowPrivate || providers.GmailServer(cfg.SMTPHost, cfg.SMTPPort)
		}
	}
	if accountProviderUsesJMAP(cfg.Provider) {
		if err := s.applyJMAPTransportPolicy(ctx, &cfg, owner.String); err != nil {
			return nil, fmt.Errorf("account %s: %w", accountID, err)
		}
	}
	return &cfg, nil
}

// applyJMAPTransportPolicy reads owner's exceptions for the session URL's
// server. They approve only that exact scheme, host and port.
func (s *AccountStore) applyJMAPTransportPolicy(ctx context.Context, cfg *models.AccountConfig, owner string) error {
	endpoint, err := jmap.ParseEndpoint(cfg.JMAPSessionURL)
	if err != nil {
		return fmt.Errorf("JMAP session URL: %w", err)
	}
	if endpoint.Scheme == "http" {
		cfg.JMAPAllowPlaintext, err = policy.PlaintextTransportAllowed(ctx, s.policyDB, owner, "http", endpoint.Host, endpoint.Port)
		if err != nil {
			return fmt.Errorf("check JMAP plaintext exception: %w", err)
		}
	}
	cfg.JMAPAllowPrivate, err = policy.PrivateTargetAllowed(ctx, s.policyDB, owner, endpoint.Scheme, endpoint.Host, endpoint.Port)
	if err != nil {
		return fmt.Errorf("check JMAP private target exception: %w", err)
	}
	return nil
}

func (s *AccountStore) GetEditData(ctx context.Context, accountID string) (*models.EditAccountData, error) {
	var data models.EditAccountData
	data.AccountID = accountID
	var emailSyncEnabled int
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT provider, provider_account_id, email_address, display_name, sender_name,
		        imap_host, imap_port, imap_tls_mode,
		        smtp_host, smtp_port, smtp_tls_mode, COALESCE(email_sync_enabled, 1), COALESCE(sync_paused, 0),
		        username, auth_method, COALESCE(smtp_username, ''), jmap_session_url, proxy_id
		 FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 0`, accountID,
	).Scan(&data.Provider, &data.ProviderAccountID, &data.EmailAddress, &data.DisplayName, &data.SenderName,
		&data.IMAPHost, &data.IMAPPort, &data.IMAPTLSMode,
		&data.SMTPHost, &data.SMTPPort, &data.SMTPTLSMode, &emailSyncEnabled, &data.SyncPaused,
		&data.Username, &data.AuthMethod, &data.SmtpUsername, &data.JMAPSessionURL, &data.ProxyID)
	if err != nil {
		return nil, fmt.Errorf("query account edit data: %w", err)
	}
	data.EmailSyncEnabled = emailSyncEnabled == 1
	data.SameSmtpAuth = data.SmtpUsername == "" || data.SmtpUsername == data.Username
	userID, err := s.db.GetAccountUserID(ctx, accountID)
	if err == nil && userID != "" {
		data.Signatures, _ = s.db.ListSignatures(ctx, userID)
		data.SignatureSettings, _ = s.db.GetAccountSignatureSettings(ctx, userID, accountID)
		data.ContactSync, _ = s.GetContactSyncConfig(ctx, userID, accountID)
		data.CalendarSync, _ = s.GetCalendarSyncConfig(ctx, userID, accountID)
		if pending, err := s.db.ImportedAccountsPending(ctx, userID); err == nil {
			if waiting, found := pending[accountID]; found {
				data.ReconnectPending = true
				data.ReconnectNeeds = waiting.Missing()
				data.ReconnectSMTP = waiting.SMTPSeparate && slices.Contains(data.ReconnectNeeds, storage.ImportedLoginMail)
				data.ReconnectContacts = waiting.Contacts
				data.ReconnectCalendar = len(waiting.Calendars) > 0
				data.ReconnectCalendars = waiting.Calendars
			}
		}
		if isBuiltinContactProvider(data.Provider) && data.ContactSync.Provider != data.Provider {
			data.ContactSync.Provider = data.Provider
			data.ContactSync.Enabled = true
		}
	}
	return &data, nil
}

func (s *AccountStore) GetCalendarSyncConfig(ctx context.Context, userID, accountID string) (models.CalendarSyncConfig, error) {
	cfg := models.CalendarSyncConfig{AccountID: accountID, UserID: userID, CalDAVUseAccountCredentials: true}
	err := s.db.Read().QueryRowContext(ctx, `
		SELECT a.provider,
		       COUNT(cs.id),
		       COALESCE(SUM(CASE WHEN cs.is_selected = 1 THEN 1 ELSE 0 END), 0)
		FROM accounts a
		LEFT JOIN calendar_sources cs
		  ON cs.account_id = a.id
		 AND cs.user_id = a.user_id
		 AND cs.is_deleted = 0
		WHERE a.user_id = ? AND a.id = ? AND COALESCE(a.is_deleting, 0) = 0
		GROUP BY a.id, a.provider`, userID, accountID).Scan(
		&cfg.Provider, &cfg.SourceCount, &cfg.SelectedSourceCount)
	if err != nil {
		return cfg, err
	}
	if cfg.Provider == "imap" || cfg.Provider == "jmap" || cfg.Provider == providers.ProviderDAV {
		// Their calendars come from a CalDAV server.
		var hasPassword, useAccountCredentials int
		err := s.db.Read().QueryRowContext(ctx, `
			SELECT base_url, username, encrypted_password IS NOT NULL, use_account_credentials
			FROM account_caldav_configs
			WHERE user_id = ? AND account_id = ?`, userID, accountID).Scan(
			&cfg.CalDAVBaseURL, &cfg.CalDAVUsername, &hasPassword, &useAccountCredentials)
		if err != nil && err != sql.ErrNoRows {
			return cfg, err
		}
		if err == nil {
			cfg.CalDAVHasPassword = hasPassword == 1
			cfg.CalDAVUseAccountCredentials = useAccountCredentials == 1
		}
	}
	sources, err := s.db.ListCalendarSourcesForAccount(ctx, userID, accountID)
	if err != nil {
		return cfg, err
	}
	if cfg.Provider == "imap" || cfg.Provider == "jmap" || cfg.Provider == providers.ProviderDAV {
		cfg.Protocol = storage.CalendarSourceProviderCalDAV
	}
	for _, source := range sources {
		if source.Provider == storage.CalendarSourceProviderJMAP {
			cfg.Protocol = storage.CalendarSourceProviderJMAP
		}
		cfg.Sources = append(cfg.Sources, models.CalendarSource{
			ID:          source.ID,
			RemoteID:    source.RemoteID,
			Name:        source.Name,
			Description: source.Description,
			TimeZone:    source.TimeZone,
			Color:       source.Color,
			AccessRole:  source.AccessRole,
			IsPrimary:   source.IsPrimary,
			IsSelected:  source.IsSelected,
		})
	}
	cfg.Enabled = cfg.SelectedSourceCount > 0
	return cfg, nil
}

// CalDAVPassword returns the separately configured CalDAV password, if any.
func (s *AccountStore) CalDAVPassword(ctx context.Context, userID, accountID string) (string, error) {
	var encrypted []byte
	err := s.db.Read().QueryRowContext(ctx, `
		SELECT encrypted_password FROM account_caldav_configs
		WHERE user_id = ? AND account_id = ?`, userID, accountID).Scan(&encrypted)
	if err == sql.ErrNoRows || (err == nil && encrypted == nil) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query CalDAV password: %w", err)
	}
	password, err := s.decryptPassword(userID, accountID, passwordKindCalDAV, encrypted)
	if err != nil {
		return "", fmt.Errorf("decrypt CalDAV password: %w", err)
	}
	if err := s.BindDAVLogin(ctx, accountID, password); err != nil {
		return "", err
	}
	return password, nil
}

// SaveCalDAVConfig stores the endpoint and authentication choice for an IMAP
// mailbox. Separate CalDAV passwords are encrypted with the account secret.
func (s *AccountStore) SaveCalDAVConfig(ctx context.Context, userID, accountID, baseURL, username, password string, useAccountCredentials bool) error {
	return s.saveCalDAVConfig(ctx, userID, accountID, baseURL, username, password, useAccountCredentials, nil)
}

func (s *AccountStore) saveCalDAVConfig(ctx context.Context, userID, accountID, baseURL, username, password string, useAccountCredentials bool, guard func(*sql.Tx) error) error {
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}
	if err := s.saveCalDAVConfigTx(ctx, tx, userID, accountID, baseURL, username, password, useAccountCredentials); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *AccountStore) saveCalDAVConfigTx(ctx context.Context, tx *sql.Tx, userID, accountID, baseURL, username, password string, useAccountCredentials bool) error {
	var encrypted []byte
	if useAccountCredentials {
		username = ""
	} else if strings.TrimSpace(password) != "" {
		var err error
		encrypted, err = s.encryptPassword(userID, accountID, passwordKindCalDAV, password)
		if err != nil {
			return fmt.Errorf("encrypt CalDAV password: %w", err)
		}
	} else {
		err := tx.QueryRowContext(ctx, `
			SELECT encrypted_password FROM account_caldav_configs
			WHERE user_id = ? AND account_id = ?`, userID, accountID).Scan(&encrypted)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO account_caldav_configs (account_id, user_id, base_url, username, encrypted_password, use_account_credentials)
		SELECT id, user_id, ?, ?, ?, ?
		FROM accounts
		WHERE id = ? AND user_id = ? AND provider IN ('imap', 'jmap', 'dav') AND COALESCE(is_deleting, 0) = 0 AND 1 = 1
		ON CONFLICT(account_id) DO UPDATE SET
			user_id = excluded.user_id,
			base_url = excluded.base_url,
			username = excluded.username,
			encrypted_password = excluded.encrypted_password,
			use_account_credentials = excluded.use_account_credentials,
			updated_at = CURRENT_TIMESTAMP`, strings.TrimSpace(baseURL), strings.TrimSpace(username), encrypted, boolInt(useAccountCredentials), accountID, userID)
	if err != nil {
		return fmt.Errorf("save CalDAV configuration: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *AccountStore) GetContactSyncConfig(ctx context.Context, userID, accountID string) (models.ContactSyncConfig, error) {
	cfg := models.ContactSyncConfig{AccountID: accountID, UserID: userID, Provider: "carddav"}
	var enabled int
	var hasPassword int
	var lastSuccess, updatedAt sql.NullString
	err := s.db.Read().QueryRowContext(ctx, `
		SELECT account_id, user_id, provider, enabled, base_url, addressbook_url, username,
		       CASE WHEN encrypted_password IS NULL THEN 0 ELSE 1 END,
		       last_sync_token, last_error, last_success_at, updated_at
		FROM account_contact_sync_configs
		WHERE user_id = ? AND account_id = ?`, userID, accountID).Scan(
		&cfg.AccountID, &cfg.UserID, &cfg.Provider, &enabled, &cfg.BaseURL, &cfg.AddressBookURL, &cfg.Username,
		&hasPassword, &cfg.LastSyncToken, &cfg.LastError, &lastSuccess, &updatedAt)
	if err == sql.ErrNoRows {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	cfg.Enabled = enabled == 1
	cfg.HasPassword = hasPassword == 1
	if lastSuccess.Valid {
		cfg.LastSuccessAt = lastSuccess.String
	}
	if updatedAt.Valid {
		cfg.UpdatedAt = updatedAt.String
	}
	cfg.AddressBooks, _ = s.listContactAddressBooks(ctx, userID, accountID)
	if len(cfg.AddressBooks) == 0 && strings.TrimSpace(cfg.AddressBookURL) != "" {
		cfg.AddressBooks = []models.ContactAddressBook{{URL: strings.TrimSpace(cfg.AddressBookURL), Default: true, Selected: true, LastSyncToken: cfg.LastSyncToken}}
	}
	return cfg, nil
}

func (s *AccountStore) listContactAddressBooks(ctx context.Context, userID, accountID string) ([]models.ContactAddressBook, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
		SELECT id, name, url, is_default, last_sync_token
		FROM account_contact_address_books
		WHERE user_id = ? AND account_id = ?
		ORDER BY is_default DESC, name COLLATE NOCASE, url`, userID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var books []models.ContactAddressBook
	for rows.Next() {
		var book models.ContactAddressBook
		var isDefault int
		if err := rows.Scan(&book.ID, &book.Name, &book.URL, &isDefault, &book.LastSyncToken); err != nil {
			return nil, err
		}
		book.URL = strings.TrimSpace(book.URL)
		if book.URL == "" {
			continue
		}
		book.Selected = true
		book.Default = isDefault == 1
		books = append(books, book)
	}
	return books, rows.Err()
}

func (s *AccountStore) SaveContactSyncConfig(ctx context.Context, userID, accountID string, cfg models.ContactSyncConfig, password string) error {
	return s.saveContactSyncConfig(ctx, userID, accountID, cfg, password, nil)
}

func (s *AccountStore) saveContactSyncConfig(ctx context.Context, userID, accountID string, cfg models.ContactSyncConfig, password string, guard func(*sql.Tx) error) error {
	var exists int
	if err := s.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`, accountID, userID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return sql.ErrNoRows
	}

	provider := strings.TrimSpace(cfg.Provider)
	if provider == "" {
		provider = "carddav"
	}
	var encrypted []byte
	if password != "" {
		var err error
		encrypted, err = s.encryptPassword(userID, accountID, passwordKindCardDAV, password)
		if err != nil {
			return err
		}
	} else {
		_ = s.db.Read().QueryRowContext(ctx, `SELECT encrypted_password FROM account_contact_sync_configs WHERE user_id = ? AND account_id = ?`, userID, accountID).Scan(&encrypted)
	}

	books := normalizeContactAddressBooks(cfg.AddressBooks, cfg.AddressBookURL)
	if len(books) > 0 {
		cfg.AddressBookURL = books[0].URL
		for _, book := range books {
			if book.Default {
				cfg.AddressBookURL = book.URL
				break
			}
		}
	}
	existingBooks, _ := s.listContactAddressBooks(ctx, userID, accountID)
	existingByURL := make(map[string]string, len(existingBooks))
	for _, book := range existingBooks {
		if strings.TrimSpace(book.URL) != "" && strings.TrimSpace(book.ID) != "" {
			existingByURL[strings.TrimSpace(book.URL)] = strings.TrimSpace(book.ID)
		}
	}
	for i := range books {
		if books[i].ID == "" {
			books[i].ID = existingByURL[books[i].URL]
		}
	}

	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO account_contact_sync_configs (account_id, user_id, provider, enabled, base_url, addressbook_url, username, encrypted_password)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			user_id = excluded.user_id,
			provider = excluded.provider,
			enabled = excluded.enabled,
			base_url = excluded.base_url,
			addressbook_url = excluded.addressbook_url,
			username = excluded.username,
			encrypted_password = excluded.encrypted_password,
			-- A JMAP state covers the whole account, so it is only good for the
			-- books it was taken with; start over after any JMAP save, and
			-- after switching provider.
			last_sync_token = CASE WHEN excluded.provider = 'jmap' OR account_contact_sync_configs.provider != excluded.provider
				THEN '' ELSE account_contact_sync_configs.last_sync_token END,
			last_error = '',
			updated_at = CURRENT_TIMESTAMP`,
		accountID, userID, provider, boolInt(cfg.Enabled), strings.TrimSpace(cfg.BaseURL), strings.TrimSpace(cfg.AddressBookURL), strings.TrimSpace(cfg.Username), encrypted)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_contact_address_books WHERE user_id = ? AND account_id = ?`, userID, accountID); err != nil {
		return err
	}
	for _, book := range books {
		bookID := strings.TrimSpace(book.ID)
		if bookID == "" {
			bookID = uuid.NewString()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO account_contact_address_books (account_id, user_id, id, url, name, is_default)
			VALUES (?, ?, ?, ?, ?, ?)`, accountID, userID, bookID, book.URL, book.Name, boolInt(book.Default)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func normalizeContactAddressBooks(books []models.ContactAddressBook, fallbackURL string) []models.ContactAddressBook {
	seen := make(map[string]bool)
	out := make([]models.ContactAddressBook, 0, len(books)+1)
	for _, book := range books {
		url := strings.TrimSpace(book.URL)
		if url == "" || seen[url] {
			continue
		}
		seen[url] = true
		book.URL = url
		book.Name = strings.TrimSpace(book.Name)
		book.Selected = true
		out = append(out, book)
	}
	if len(out) == 0 {
		fallbackURL = strings.TrimSpace(fallbackURL)
		if fallbackURL != "" {
			out = append(out, models.ContactAddressBook{URL: fallbackURL, Selected: true, Default: true})
		}
	}
	defaultSet := false
	for i := range out {
		if out[i].Default {
			if defaultSet {
				out[i].Default = false
				continue
			}
			defaultSet = true
		}
	}
	if len(out) > 0 && !defaultSet {
		out[0].Default = true
	}
	return out
}

func (s *AccountStore) DecryptContactSyncPassword(ctx context.Context, userID, accountID string) (string, error) {
	var encrypted []byte
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT encrypted_password FROM account_contact_sync_configs WHERE user_id = ? AND account_id = ?`, userID, accountID,
	).Scan(&encrypted)
	if err != nil {
		return "", err
	}
	if encrypted == nil {
		return "", nil
	}
	password, err := s.decryptPassword(userID, accountID, passwordKindCardDAV, encrypted)
	if err != nil {
		return "", err
	}
	if err := s.BindDAVLogin(ctx, accountID, password); err != nil {
		return "", err
	}
	return password, nil
}

func (s *AccountStore) MarkContactSyncSuccess(ctx context.Context, userID, accountID, syncToken string) error {
	_, err := s.db.Write().ExecContext(ctx, `
		UPDATE account_contact_sync_configs
		SET last_sync_token = ?, last_success_at = CURRENT_TIMESTAMP, last_error = '', updated_at = CURRENT_TIMESTAMP
		WHERE user_id = ? AND account_id = ?`, strings.TrimSpace(syncToken), userID, accountID)
	return err
}

func (s *AccountStore) MarkContactAddressBookSyncSuccess(ctx context.Context, userID, accountID, addressBookURL, syncToken string) error {
	_, err := s.db.Write().ExecContext(ctx, `
		UPDATE account_contact_address_books
		SET last_sync_token = ?, last_success_at = CURRENT_TIMESTAMP, last_error = '', updated_at = CURRENT_TIMESTAMP
		WHERE user_id = ? AND account_id = ? AND url = ?`, strings.TrimSpace(syncToken), userID, accountID, strings.TrimSpace(addressBookURL))
	return err
}

func (s *AccountStore) MarkContactSyncError(ctx context.Context, userID, accountID, message string) error {
	_, err := s.db.Write().ExecContext(ctx, `
		UPDATE account_contact_sync_configs
		SET last_error = ?, updated_at = CURRENT_TIMESTAMP
		WHERE user_id = ? AND account_id = ?`, strings.TrimSpace(message), userID, accountID)
	return err
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func accountProviderUsesGraphMail(provider string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), "outlook")
}

func accountProviderUsesJMAP(provider string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), "jmap")
}

// accountProviderHasNoMail reports whether the account is only a CalDAV or
// CardDAV server, with no mailbox.
func accountProviderHasNoMail(provider string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), providers.ProviderDAV)
}

// accountProviderKeepsMailTransports reports whether the account keeps IMAP
// and SMTP settings: not Outlook, which uses only Graph, JMAP, or an account
// with no mail. Gmail keeps them although its mail goes through the Gmail
// API, for the IMAP fallback.
func accountProviderKeepsMailTransports(provider string) bool {
	return !accountProviderUsesGraphMail(provider) && !accountProviderUsesJMAP(provider) && !accountProviderHasNoMail(provider)
}

// normalizeJMAPSessionURL accepts an absolute http or https URL without
// embedded credentials, since the password is stored separately.
func normalizeJMAPSessionURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("JMAP session URL is required")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("JMAP session URL is invalid: %w", err)
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return "", errors.New("JMAP session URL must start with https:// or http://")
	}
	if parsed.Host == "" {
		return "", errors.New("JMAP session URL has no server")
	}
	if parsed.User != nil {
		return "", errors.New("JMAP session URL must not contain a username or password")
	}
	return parsed.String(), nil
}

// normalizeAccountMailTLSModes checks an account's connection security
// against owner's server exceptions.
func (s *AccountStore) normalizeAccountMailTLSModes(ctx context.Context, owner string, req *models.CreateAccountRequest, fillDefaults bool) error {
	if !accountProviderKeepsMailTransports(req.Provider) {
		return nil
	}
	if fillDefaults && strings.TrimSpace(req.IMAPTLSMode) == "" {
		req.IMAPTLSMode = mailtransport.TLSModeImplicit
	}
	if fillDefaults && strings.TrimSpace(req.SMTPTLSMode) == "" {
		req.SMTPTLSMode = mailtransport.TLSModeImplicit
	}
	if strings.TrimSpace(req.IMAPTLSMode) != "" {
		allowPlaintext, err := policy.PlaintextTransportAllowed(ctx, s.policyDB, owner, "imap", req.IMAPHost, req.IMAPPort)
		if err != nil {
			return fmt.Errorf("check IMAP security exception: %w", err)
		}
		mode, err := mailtransport.RequireTLSModeWithPlaintext("IMAP", req.IMAPTLSMode, allowPlaintext)
		if err != nil {
			return err
		}
		req.IMAPTLSMode = mode
	}
	if strings.TrimSpace(req.SMTPTLSMode) != "" {
		allowPlaintext, err := policy.PlaintextTransportAllowed(ctx, s.policyDB, owner, "smtp", req.SMTPHost, req.SMTPPort)
		if err != nil {
			return fmt.Errorf("check SMTP security exception: %w", err)
		}
		mode, err := mailtransport.RequireTLSModeWithPlaintext("SMTP", req.SMTPTLSMode, allowPlaintext)
		if err != nil {
			return err
		}
		req.SMTPTLSMode = mode
	}
	if (req.IMAPTLSMode == mailtransport.TLSModePlaintext || req.SMTPTLSMode == mailtransport.TLSModePlaintext) && !strings.EqualFold(strings.TrimSpace(req.AuthMethod), "plain") {
		return fmt.Errorf("OAuth authentication is not allowed over a plaintext connection")
	}
	return nil
}

func isBuiltinContactProvider(provider string) bool {
	switch strings.TrimSpace(provider) {
	case "gmail", "outlook":
		return true
	default:
		return false
	}
}

func (s *AccountStore) CreateAccount(ctx context.Context, userID string, req *models.CreateAccountRequest) (*models.Account, error) {
	id := generateAccountID(req.EmailAddress)
	if accountProviderHasNoMail(req.Provider) {
		// An account with no mail has no address to name it by.
		id = generateAccountID("dav_" + strings.ReplaceAll(uuid.NewString(), "-", ""))
	} else if inUse, err := s.accountIDInUse(ctx, id); err != nil {
		return nil, err
	} else if inUse {
		// Another mailbox with this address has the ID made from it.
		id = generateAccountID(req.EmailAddress + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12])
	}
	return s.createAccountWithID(ctx, userID, id, req, true)
}

// prepareAccountCreation fills in an account's defaults and checks its
// connection security against owner's server exceptions.
func (s *AccountStore) prepareAccountCreation(ctx context.Context, owner string, req *models.CreateAccountRequest) error {
	if req.Provider == "" {
		req.Provider = "imap"
	}
	if accountProviderUsesGraphMail(req.Provider) {
		req.IMAPHost = ""
		req.IMAPPort = 0
		req.IMAPTLSMode = ""
		req.SMTPHost = ""
		req.SMTPPort = 0
		req.SMTPTLSMode = ""
		req.Username = ""
		req.SmtpUsername = ""
		req.SmtpPassword = ""
		req.AuthMethod = "oauth2"
	} else if accountProviderHasNoMail(req.Provider) {
		// The username and password sign in to the CalDAV or CardDAV server.
		req.EmailAddress = ""
		req.IMAPHost = ""
		req.IMAPPort = 0
		req.IMAPTLSMode = ""
		req.SMTPHost = ""
		req.SMTPPort = 0
		req.SMTPTLSMode = ""
		req.SmtpUsername = ""
		req.SmtpPassword = ""
		req.AuthMethod = "plain"
		req.EmailSyncDisabled = true
		req.SenderName = ""
	} else if accountProviderUsesJMAP(req.Provider) {
		sessionURL, err := normalizeJMAPSessionURL(req.JMAPSessionURL)
		if err != nil {
			return err
		}
		req.JMAPSessionURL = sessionURL
		// The username and password log in to JMAP; nothing goes over IMAP or SMTP.
		req.IMAPHost = ""
		req.IMAPPort = 0
		req.IMAPTLSMode = ""
		req.SMTPHost = ""
		req.SMTPPort = 0
		req.SMTPTLSMode = ""
		req.SmtpUsername = ""
		req.SmtpPassword = ""
		req.AuthMethod = "plain"
	} else {
		if req.IMAPPort == 0 {
			req.IMAPPort = 993
		}
		if req.SMTPPort == 0 {
			req.SMTPPort = 465
		}
		if req.AuthMethod == "" {
			req.AuthMethod = "plain"
		}
	}
	if !accountProviderUsesJMAP(req.Provider) {
		req.JMAPSessionURL = ""
	}
	if err := s.normalizeAccountMailTLSModes(ctx, owner, req, true); err != nil {
		return err
	}
	return nil
}

func (s *AccountStore) createAccountWithID(ctx context.Context, userID, id string, req *models.CreateAccountRequest, purgeDeleting bool) (*models.Account, error) {
	if err := s.prepareAccountCreation(ctx, userID, req); err != nil {
		return nil, err
	}
	if err := s.checkMailAllowlist(ctx, userID, requestMailbox(req)); err != nil {
		return nil, err
	}
	limit, err := s.checkAccountLimit(ctx, userID)
	if err != nil {
		return nil, err
	}
	req.ProxyID = strings.TrimSpace(req.ProxyID)
	if err := s.checkProxyChoice(ctx, userID, req.ProxyID); err != nil {
		return nil, err
	}
	if purgeDeleting {
		if err := s.purgeDeletingAccountForCreate(ctx, userID, id); err != nil {
			return nil, fmt.Errorf("purge deleting account: %w", err)
		}
	}

	encrypted, err := s.encryptPassword(userID, id, passwordKindIMAP, req.Password)
	if err != nil {
		return nil, fmt.Errorf("encrypt password: %w", err)
	}

	var encryptedSmtpPw []byte
	if req.SmtpPassword != "" {
		encryptedSmtpPw, err = s.encryptPassword(userID, id, passwordKindSMTP, req.SmtpPassword)
		if err != nil {
			return nil, fmt.Errorf("encrypt smtp password: %w", err)
		}
	}

	initials := extractInitials(req.DisplayName)
	color := generateColor(id)

	query := `INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address, display_name, color, initials,
		  imap_host, imap_port, imap_tls_mode,
		  smtp_host, smtp_port, smtp_tls_mode,
		  username, encrypted_password, auth_method,
		  smtp_username, encrypted_smtp_password, jmap_session_url, email_sync_enabled, proxy_id, sender_name, sort_order)
		 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
		        (SELECT COALESCE(MAX(sort_order), -1) + 1 FROM accounts WHERE user_id = ?)`
	args := []any{
		id, userID, req.Provider, req.ProviderAccountID, req.EmailAddress, req.DisplayName, color, initials,
		req.IMAPHost, req.IMAPPort, req.IMAPTLSMode,
		req.SMTPHost, req.SMTPPort, req.SMTPTLSMode,
		req.Username, encrypted, req.AuthMethod,
		req.SmtpUsername, encryptedSmtpPw, req.JMAPSessionURL, boolInt(!req.EmailSyncDisabled), req.ProxyID,
		storage.NormalizeAccountSenderName(req.SenderName), userID}
	var conditions []string
	if purgeDeleting {
		// An account being deleted with this ID was purged above, so a row with
		// it is an account created meanwhile.
		conditions = append(conditions, `NOT EXISTS (SELECT 1 FROM accounts WHERE id = ?)`)
		args = append(args, id)
	}
	if limit > 0 {
		// Checked again as the row goes in, so two accounts added at once
		// can't both take the last place.
		conditions = append(conditions, `(`+countedAccountsSQL+`) < ?`)
		args = append(args, userID, limit)
	}
	if len(conditions) > 0 {
		query += ` WHERE ` + strings.Join(conditions, ` AND `)
	}
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("insert account: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return nil, err
	} else if n != 1 {
		var count int
		if err := tx.QueryRowContext(ctx, countedAccountsSQL, userID).Scan(&count); err != nil {
			return nil, err
		}
		if limit > 0 && count >= limit {
			return nil, &AccountLimitError{Max: limit}
		}
		return nil, ErrMailboxExists
	}
	// The same mailbox may be in different user stores, but only once in each.
	if taken, err := mailboxConnectedTx(ctx, tx, id); err != nil {
		return nil, err
	} else if taken {
		return nil, ErrMailboxExists
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &models.Account{
		ID:       id,
		Email:    req.EmailAddress,
		Name:     req.DisplayName,
		Color:    color,
		Initials: initials,
	}, nil
}

func (s *AccountStore) UpdateAccount(ctx context.Context, accountID string, req *models.CreateAccountRequest) error {
	return s.updateAccount(ctx, accountID, "", req)
}

func (s *AccountStore) updateAccount(ctx context.Context, accountID, userID string, req *models.CreateAccountRequest) error {
	// The account's owner's exceptions apply; an account that isn't there
	// is refused below.
	owner, err := s.accountOwner(ctx, accountID, userID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("find the account's owner: %w", err)
	}
	if err := s.normalizeAccountMailTLSModes(ctx, owner, req, false); err != nil {
		return err
	}
	if err := s.checkUpdatedMailbox(ctx, accountID, userID, req); err != nil {
		return err
	}
	// These hold for every type of account, whatever type the request says
	// it is.
	saved, err := s.SavedPasswordServers(ctx, accountID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read the account's servers: %w", err)
	}
	if err == nil {
		if changesAccountType(saved, req) {
			return ErrAccountTypeFixed
		}
		// An Outlook account keeps no servers, so any named are dropped below.
		if !accountProviderUsesGraphMail(req.Provider) {
			if err := CheckSavedPasswordServers(saved, req); err != nil {
				return err
			}
		}
	}
	setClauses := []string{}
	args := []any{}

	if req.EmailAddress != "" {
		setClauses = append(setClauses, "email_address = ?")
		args = append(args, req.EmailAddress)
	}
	if req.DisplayName != "" {
		setClauses = append(setClauses, "display_name = ?")
		args = append(args, req.DisplayName)
	}
	if req.Provider != "" {
		setClauses = append(setClauses, "provider = ?")
		args = append(args, req.Provider)
	}
	if req.ProviderAccountID != "" {
		setClauses = append(setClauses, "provider_account_id = ?")
		args = append(args, req.ProviderAccountID)
	}
	if accountProviderUsesGraphMail(req.Provider) {
		setClauses = append(setClauses,
			"imap_host = ?", "imap_port = ?", "imap_tls_mode = ?",
			"smtp_host = ?", "smtp_port = ?", "smtp_tls_mode = ?",
			"username = ?", "smtp_username = ?", "auth_method = ?",
		)
		args = append(args, "", 0, "", "", 0, "", "", "", "oauth2")
	} else if accountProviderUsesJMAP(req.Provider) {
		setClauses = append(setClauses,
			"imap_host = ?", "imap_port = ?", "imap_tls_mode = ?",
			"smtp_host = ?", "smtp_port = ?", "smtp_tls_mode = ?",
			"smtp_username = ?", "encrypted_smtp_password = ?", "auth_method = ?",
		)
		args = append(args, "", 0, "", "", 0, "", "", nil, "plain")
		if req.JMAPSessionURL != "" {
			sessionURL, err := normalizeJMAPSessionURL(req.JMAPSessionURL)
			if err != nil {
				return err
			}
			setClauses = append(setClauses, "jmap_session_url = ?")
			args = append(args, sessionURL)
		}
		if req.Username != "" {
			setClauses = append(setClauses, "username = ?")
			args = append(args, req.Username)
		}
	} else {
		if req.IMAPHost != "" {
			setClauses = append(setClauses, "imap_host = ?")
			args = append(args, req.IMAPHost)
		}
		if req.IMAPPort != 0 {
			setClauses = append(setClauses, "imap_port = ?")
			args = append(args, req.IMAPPort)
		}
		if req.IMAPTLSMode != "" {
			setClauses = append(setClauses, "imap_tls_mode = ?")
			args = append(args, req.IMAPTLSMode)
		}
		if req.SMTPHost != "" {
			setClauses = append(setClauses, "smtp_host = ?")
			args = append(args, req.SMTPHost)
		}
		if req.SMTPPort != 0 {
			setClauses = append(setClauses, "smtp_port = ?")
			args = append(args, req.SMTPPort)
		}
		if req.SMTPTLSMode != "" {
			setClauses = append(setClauses, "smtp_tls_mode = ?")
			args = append(args, req.SMTPTLSMode)
		}
		if req.Username != "" {
			setClauses = append(setClauses, "username = ?")
			args = append(args, req.Username)
		}
		if req.AuthMethod != "" {
			setClauses = append(setClauses, "auth_method = ?")
			args = append(args, req.AuthMethod)
		}
		if req.SmtpUsername != "" {
			setClauses = append(setClauses, "smtp_username = ?")
			args = append(args, req.SmtpUsername)
		}
	}
	if req.Password != "" || (accountProviderKeepsMailTransports(req.Provider) && req.SmtpPassword != "") {
		owner, err := s.accountOwner(ctx, accountID, userID)
		if err != nil {
			return err
		}
		userID = owner
	}
	if req.Password != "" {
		encrypted, err := s.encryptPassword(userID, accountID, passwordKindIMAP, req.Password)
		if err != nil {
			return fmt.Errorf("encrypt password: %w", err)
		}
		setClauses = append(setClauses, "encrypted_password = ?")
		args = append(args, encrypted)
	}
	if accountProviderKeepsMailTransports(req.Provider) && req.SmtpPassword != "" {
		encrypted, err := s.encryptPassword(userID, accountID, passwordKindSMTP, req.SmtpPassword)
		if err != nil {
			return fmt.Errorf("encrypt smtp password: %w", err)
		}
		setClauses = append(setClauses, "encrypted_smtp_password = ?")
		args = append(args, encrypted)
	}

	if len(setClauses) == 0 {
		return nil
	}

	setClauses = append(setClauses, "updated_at = CURRENT_TIMESTAMP")
	args = append(args, accountID)

	query := fmt.Sprintf("UPDATE accounts SET %s WHERE id = ? AND COALESCE(is_deleting, 0) = 0", strings.Join(setClauses, ", "))
	if userID != "" {
		query += ` AND user_id = ?`
		args = append(args, userID)
	}
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if userID != "" {
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrMailboxExists
		}
		// An edit can't make the account another one already connected.
		if taken, err := mailboxConnectedTx(ctx, tx, accountID); err != nil {
			return err
		} else if taken {
			return ErrMailboxExists
		}
	}
	return tx.Commit()
}

// accountOwner returns the user an account belongs to, checking it against
// the caller's user when one is given.
func (s *AccountStore) accountOwner(ctx context.Context, accountID, userID string) (string, error) {
	var owner string
	err := s.db.Read().QueryRowContext(ctx, `SELECT user_id FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 0`, accountID).Scan(&owner)
	if err == nil && userID != "" && owner != userID {
		return "", sql.ErrNoRows
	}
	return owner, err
}

// OAuthAccountSubject returns the Google or Microsoft account ID stored for
// the user's account signed in to provider with OAuth, "" for an account
// saved before Gofer kept it. found is false when the user has no such
// account, or it is being deleted.
func (s *AccountStore) OAuthAccountSubject(ctx context.Context, userID, accountID, provider string) (subject string, found bool, err error) {
	err = s.db.Read().QueryRowContext(ctx,
		`SELECT provider_account_id FROM accounts
		 WHERE id = ? AND user_id = ? AND provider = ? AND auth_method = 'oauth2' AND COALESCE(is_deleting, 0) = 0`,
		accountID, userID, provider).Scan(&subject)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("load account sign-in: %w", err)
	}
	return strings.TrimSpace(subject), true, nil
}

// FindProviderAccountID returns the user's account signed in to the
// provider's account providerAccountID, or "" when there is none. An account
// saved before Gofer kept that ID matches by provider and address instead. An
// account signed in to another account of the same provider never matches,
// even with the same address: it is a different mailbox.
func (s *AccountStore) FindProviderAccountID(ctx context.Context, userID, provider, providerAccountID, email string) (string, error) {
	var id string
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT id FROM accounts
		 WHERE user_id = ? AND COALESCE(is_deleting, 0) = 0
		   AND (
		     (provider = ? AND provider_account_id = ? AND provider_account_id != '')
		     OR (provider = ? AND email_address = ? COLLATE NOCASE AND auth_method = 'oauth2' AND provider_account_id = '')
		     OR (email_address = ? COLLATE NOCASE AND auth_method = 'oauth2' AND ? = 'gmail' AND imap_host = 'imap.gmail.com' AND provider_account_id = '')
		   )
		 ORDER BY provider_account_id != '' DESC
		 LIMIT 1`,
		userID, provider, providerAccountID, provider, email, email, provider,
	).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *AccountStore) FindDeletingAccountIDByEmail(ctx context.Context, userID, email string) (string, error) {
	id := generateAccountID(email)
	var accountID string
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT id FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 1`,
		id, userID,
	).Scan(&accountID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return accountID, nil
}

func (s *AccountStore) IsAccountDeleting(ctx context.Context, accountID string) (bool, error) {
	var isDeleting int
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(is_deleting, 0) FROM accounts WHERE id = ?`,
		accountID,
	).Scan(&isDeleting)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return isDeleting == 1, nil
}

func (s *AccountStore) ListDeletingAccountIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.Read().QueryContext(ctx,
		`SELECT id FROM accounts WHERE COALESCE(is_deleting, 0) = 1 ORDER BY updated_at, id`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *AccountStore) purgeDeletingAccountForCreate(ctx context.Context, userID, accountID string) error {
	var existingID string
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT id FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 1`,
		accountID, userID,
	).Scan(&existingID)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return s.DeleteAccount(ctx, existingID)
}

func (s *AccountStore) UpdateAccountColor(ctx context.Context, userID, accountID, color string) error {
	res, err := s.db.Write().ExecContext(ctx,
		`UPDATE accounts SET color = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`,
		color, accountID, userID)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SetLocalFoldersHidden hides or shows the user's Local folders, the only
// account that can be hidden.
func (s *AccountStore) SetLocalFoldersHidden(ctx context.Context, userID, accountID string, hidden bool) error {
	res, err := s.db.Write().ExecContext(ctx,
		`UPDATE accounts SET hidden = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND user_id = ? AND provider = 'local'`,
		hidden, accountID, userID)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *AccountStore) SetEmailSyncEnabled(ctx context.Context, userID, accountID string, enabled bool) error {
	value := 0
	if enabled {
		value = 1
	}
	res, err := s.db.Write().ExecContext(ctx,
		`UPDATE accounts SET email_sync_enabled = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`,
		value, accountID, userID)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *AccountStore) SetContactSyncEnabled(ctx context.Context, userID, accountID string, enabled bool) error {
	value := 0
	if enabled {
		value = 1
	}
	var provider string
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT provider FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`,
		accountID, userID).Scan(&provider); err != nil {
		return err
	}
	if isBuiltinContactProvider(provider) {
		_, err := s.db.Write().ExecContext(ctx, `
			INSERT INTO account_contact_sync_configs (account_id, user_id, provider, enabled)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(account_id) DO UPDATE SET
				user_id = excluded.user_id,
				provider = excluded.provider,
				enabled = excluded.enabled,
				updated_at = CURRENT_TIMESTAMP`, accountID, userID, provider, value)
		return err
	}
	res, err := s.db.Write().ExecContext(ctx,
		`UPDATE account_contact_sync_configs SET enabled = ?, updated_at = CURRENT_TIMESTAMP WHERE account_id = ? AND user_id = ?`,
		value, accountID, userID)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *AccountStore) SetCalendarSyncEnabled(ctx context.Context, userID, accountID string, enabled bool) error {
	value := 0
	if enabled {
		value = 1
	}
	res, err := s.db.Write().ExecContext(ctx, `
		UPDATE calendar_sources
		SET is_selected = ?, updated_at = CURRENT_TIMESTAMP
		WHERE account_id = ? AND user_id = ? AND is_deleted = 0`, value, accountID, userID)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *AccountStore) DeleteAccount(ctx context.Context, accountID string) error {
	return s.DeleteAccountWithProgress(ctx, accountID, nil)
}

func (s *AccountStore) DeleteAccountWithProgress(ctx context.Context, accountID string, progress func(AccountDeletionProgress)) error {
	deleting, err := s.IsAccountDeleting(ctx, accountID)
	if err != nil {
		return err
	}
	if !deleting {
		return nil
	}

	statements := []accountDeletionStatement{
		{
			step:  "unlink message thread parents",
			table: "messages",
			sql: `UPDATE messages
			      SET thread_parent_id = NULL
			      WHERE rowid IN (
			          SELECT rowid
			          FROM messages
			          WHERE account_id = ? AND thread_parent_id IS NOT NULL
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete message search",
			table: "message_search",
			sql: `DELETE FROM message_search
			      WHERE rowid IN (SELECT rowid FROM message_search WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete legacy message search docs",
			table: "message_search_docs",
			sql: `DELETE FROM message_search_docs
			      WHERE rowid IN (
			          SELECT msd.rowid
			          FROM message_search_docs msd
			          JOIN messages m ON m.id = msd.message_id
			          WHERE m.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete folder thread state",
			table: "folder_thread_state",
			sql: `DELETE FROM folder_thread_state
			      WHERE rowid IN (SELECT rowid FROM folder_thread_state WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete scheduled sends",
			table: "outgoing_sends",
			sql: `DELETE FROM outgoing_sends
			      WHERE rowid IN (SELECT rowid FROM outgoing_sends WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete message mutations",
			table: "message_mutations",
			sql: `DELETE FROM message_mutations
			      WHERE rowid IN (SELECT rowid FROM message_mutations WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete IMAP draft operations",
			table: "imap_draft_operations",
			sql: `DELETE FROM imap_draft_operations
			      WHERE rowid IN (SELECT rowid FROM imap_draft_operations WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete IMAP draft state",
			table: "imap_draft_states",
			sql: `DELETE FROM imap_draft_states
			      WHERE rowid IN (SELECT rowid FROM imap_draft_states WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete label mutation queue",
			table: "label_mutation_queue",
			sql: `DELETE FROM label_mutation_queue
			      WHERE rowid IN (SELECT rowid FROM label_mutation_queue WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete unresolved references",
			table: "unresolved_references",
			sql: `DELETE FROM unresolved_references
			      WHERE rowid IN (SELECT rowid FROM unresolved_references WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete threads",
			table: "threads",
			sql: `DELETE FROM threads
			      WHERE rowid IN (SELECT rowid FROM threads WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete message folder state by folder",
			table: "message_folder_state",
			sql: `DELETE FROM message_folder_state
			      WHERE rowid IN (
			          SELECT mfs.rowid
			          FROM message_folder_state mfs
			          JOIN folders f ON f.id = mfs.folder_id
			          WHERE f.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete message folder state by message",
			table: "message_folder_state",
			sql: `DELETE FROM message_folder_state
			      WHERE rowid IN (
			          SELECT mfs.rowid
			          FROM message_folder_state mfs
			          JOIN messages m ON m.id = mfs.message_id
			          WHERE m.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete message labels by label",
			table: "message_labels",
			sql: `DELETE FROM message_labels
			      WHERE rowid IN (
			          SELECT ml.rowid
			          FROM message_labels ml
			          JOIN labels l ON l.id = ml.label_id
			          WHERE l.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete message labels by message",
			table: "message_labels",
			sql: `DELETE FROM message_labels
			      WHERE rowid IN (
			          SELECT ml.rowid
			          FROM message_labels ml
			          JOIN messages m ON m.id = ml.message_id
			          WHERE m.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete attachments",
			table: "attachments",
			sql: `DELETE FROM attachments
			      WHERE rowid IN (
			          SELECT a.rowid
			          FROM attachments a
			          JOIN messages m ON m.id = a.message_id
			          WHERE m.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete message recipients",
			table: "message_recipients",
			sql: `DELETE FROM message_recipients
			      WHERE rowid IN (
			          SELECT mr.rowid
			          FROM message_recipients mr
			          JOIN messages m ON m.id = mr.message_id
			          WHERE m.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete message references",
			table: "message_references",
			sql: `DELETE FROM message_references
			      WHERE rowid IN (
			          SELECT mr.rowid
			          FROM message_references mr
			          JOIN messages m ON m.id = mr.message_id
			          WHERE m.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete remote content state",
			table: "remote_content_messages",
			sql: `DELETE FROM remote_content_messages
			      WHERE rowid IN (
			          SELECT rcm.rowid
			          FROM remote_content_messages rcm
			          JOIN messages m ON m.id = rcm.message_id
			          WHERE m.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete messages",
			table: "messages",
			sql: `DELETE FROM messages
			      WHERE rowid IN (SELECT rowid FROM messages WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete sync state",
			table: "sync_state",
			sql: `DELETE FROM sync_state
			      WHERE rowid IN (SELECT rowid FROM sync_state WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete folders",
			table: "folders",
			sql: `DELETE FROM folders
			      WHERE rowid IN (SELECT rowid FROM folders WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete labels",
			table: "labels",
			sql: `DELETE FROM labels
			      WHERE rowid IN (SELECT rowid FROM labels WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete label sync state",
			table: "label_sync_state",
			sql: `DELETE FROM label_sync_state
			      WHERE rowid IN (SELECT rowid FROM label_sync_state WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete gmail watch state",
			table: "gmail_watch_state",
			sql: `DELETE FROM gmail_watch_state
			      WHERE account_id IN (SELECT account_id FROM gmail_watch_state WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete gmail poll state",
			table: "gmail_poll_state",
			sql: `DELETE FROM gmail_poll_state
			      WHERE account_id IN (SELECT account_id FROM gmail_poll_state WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete account contact address books",
			table: "account_contact_address_books",
			sql: `DELETE FROM account_contact_address_books
			      WHERE rowid IN (SELECT rowid FROM account_contact_address_books WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete account contact sync config",
			table: "account_contact_sync_configs",
			sql: `DELETE FROM account_contact_sync_configs
			      WHERE account_id IN (SELECT account_id FROM account_contact_sync_configs WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete account signature settings",
			table: "account_signature_settings",
			sql: `DELETE FROM account_signature_settings
			      WHERE account_id IN (SELECT account_id FROM account_signature_settings WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete contact card groups by card",
			table: "contact_card_groups",
			sql: `DELETE FROM contact_card_groups
			      WHERE rowid IN (
			          SELECT ccg.rowid
			          FROM contact_card_groups ccg
			          JOIN contact_cards cc ON cc.id = ccg.card_id
			          WHERE cc.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete contact card groups by group",
			table: "contact_card_groups",
			sql: `DELETE FROM contact_card_groups
			      WHERE rowid IN (
			          SELECT ccg.rowid
			          FROM contact_card_groups ccg
			          JOIN contact_groups cg ON cg.id = ccg.group_id
			          WHERE cg.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete contact fields",
			table: "contact_fields",
			sql: `DELETE FROM contact_fields
			      WHERE rowid IN (
			          SELECT cf.rowid
			          FROM contact_fields cf
			          JOIN contact_cards cc ON cc.id = cf.card_id
			          WHERE cc.account_id = ?
			          LIMIT ?
			      )`,
		},
		{
			step:  "delete contacts to resolve",
			table: "contact_remote_deletions",
			sql: `DELETE FROM contact_remote_deletions
			      WHERE rowid IN (SELECT rowid FROM contact_remote_deletions WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete contact conflicts",
			table: "contact_conflicts",
			sql: `DELETE FROM contact_conflicts
			      WHERE rowid IN (SELECT rowid FROM contact_conflicts WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete contact sync memberships",
			table: "contact_sync_memberships",
			sql: `DELETE FROM contact_sync_memberships
			      WHERE rowid IN (SELECT rowid FROM contact_sync_memberships WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete contact cards",
			table: "contact_cards",
			sql: `DELETE FROM contact_cards
			      WHERE rowid IN (SELECT rowid FROM contact_cards WHERE account_id = ? LIMIT ?)`,
		},
		{
			step:  "delete contact groups",
			table: "contact_groups",
			sql: `DELETE FROM contact_groups
			      WHERE rowid IN (SELECT rowid FROM contact_groups WHERE account_id = ? LIMIT ?)`,
		},
	}
	for _, statement := range statements {
		if err := s.runAccountDeletionStatement(ctx, accountID, statement, progress); err != nil {
			return err
		}
	}

	result, err := s.db.Write().ExecContext(ctx, `DELETE FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 1`, accountID)
	if err != nil {
		return err
	}
	if progress != nil {
		if rows, err := result.RowsAffected(); err == nil && rows > 0 {
			progress(AccountDeletionProgress{Step: "delete account", RowsAffected: rows, TotalStepRowsAffected: rows})
		}
	}
	return nil
}

type accountDeletionStatement struct {
	step  string
	table string
	sql   string
}

func (s *AccountStore) runAccountDeletionStatement(ctx context.Context, accountID string, statement accountDeletionStatement, progress func(AccountDeletionProgress)) error {
	exists, err := s.tableExists(ctx, statement.table)
	if err != nil {
		return fmt.Errorf("check %s table: %w", statement.table, err)
	}
	if !exists {
		return nil
	}

	var total int64
	for {
		result, err := s.db.Write().ExecContext(ctx, statement.sql, accountID, accountDeletionBatchSize)
		if err != nil {
			return fmt.Errorf("%s: %w", statement.step, err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("%s rows affected: %w", statement.step, err)
		}
		if rows <= 0 {
			return nil
		}
		total += rows
		if progress != nil {
			progress(AccountDeletionProgress{Step: statement.step, RowsAffected: rows, TotalStepRowsAffected: total})
		}
	}
}

func (s *AccountStore) tableExists(ctx context.Context, table string) (bool, error) {
	var name string
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT name FROM sqlite_schema WHERE type IN ('table', 'view') AND name = ?`, table,
	).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *AccountStore) MarkAccountDeleting(ctx context.Context, accountID string) error {
	_, err := s.db.Write().ExecContext(ctx, `UPDATE accounts SET is_deleting = 1, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, accountID)
	return err
}

func (s *AccountStore) AccountDeletionStatus(ctx context.Context, userID, accountID string) (string, error) {
	userID = strings.TrimSpace(userID)
	accountID = strings.TrimSpace(accountID)
	if userID == "" || accountID == "" {
		return "deleted", nil
	}
	var deleting int
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(is_deleting, 0) FROM accounts WHERE id = ? AND user_id = ?`,
		accountID, userID,
	).Scan(&deleting)
	if err == sql.ErrNoRows {
		return "deleted", nil
	}
	if err != nil {
		return "", err
	}
	if deleting == 1 {
		return "deleting", nil
	}
	return "active", nil
}

func (s *AccountStore) GetAccountByID(ctx context.Context, accountID string) (*models.Account, error) {
	return s.getAccountByID(ctx, accountID, "")
}

func (s *AccountStore) GetAccountByIDForUser(ctx context.Context, userID, accountID string) (*models.Account, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(accountID) == "" {
		return nil, nil
	}
	return s.getAccountByID(ctx, accountID, userID)
}

func (s *AccountStore) getAccountByID(ctx context.Context, accountID, userID string) (*models.Account, error) {
	var a models.Account
	var emailSyncEnabled, contactSyncEnabled, calendarSyncEnabled int
	where := "a.id = ?"
	args := []any{accountID}
	if userID != "" {
		where += " AND a.user_id = ?"
		args = append(args, userID)
	}
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT a.id, a.provider, a.email_address, a.display_name, a.sender_name, a.default_identity_id, a.color, a.initials, COALESCE(a.email_sync_enabled, 1),
		        COALESCE(a.email_sync_error, ''), COALESCE(a.email_sync_error_at, ''), COALESCE(a.sync_paused, 0),
		        CASE WHEN a.provider IN ('gmail', 'outlook') THEN COALESCE(acc.enabled, 1) ELSE COALESCE(acc.enabled, 0) END AS contact_sync_enabled,
		        CASE WHEN a.provider IN ('gmail', 'outlook') THEN a.provider ELSE COALESCE(acc.provider, '') END AS contact_sync_provider,
		        CASE WHEN EXISTS (
		            SELECT 1 FROM calendar_sources cs
		            WHERE cs.account_id = a.id AND cs.user_id = a.user_id
		              AND cs.is_deleted = 0 AND cs.is_selected = 1
		        ) THEN 1 ELSE 0 END AS calendar_sync_enabled,
		        `+storage.DAVAccountColumns+`
		 FROM accounts a
		 LEFT JOIN account_contact_sync_configs acc ON acc.account_id = a.id AND acc.user_id = a.user_id
		 WHERE `+where+` AND COALESCE(a.is_deleting, 0) = 0`, args...,
	).Scan(&a.ID, &a.Provider, &a.Email, &a.Name, &a.SenderName, &a.DefaultIdentityID, &a.Color, &a.Initials, &emailSyncEnabled, &a.EmailSyncError, &a.EmailSyncErrorAt, &a.SyncPaused, &contactSyncEnabled, &a.ContactSyncProvider, &calendarSyncEnabled, &a.DAVService, &a.DAVLogin, &a.DAVServer)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.EmailSyncEnabled = emailSyncEnabled == 1
	a.ContactSyncEnabled = contactSyncEnabled == 1
	a.CalendarSyncEnabled = calendarSyncEnabled == 1
	if a.MissingFolderRoles, err = s.db.MissingFolderRoles(ctx, a.ID, a.Provider); err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *AccountStore) GetFirstAccountID(ctx context.Context, userID string) string {
	var id string
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT id FROM accounts WHERE user_id = ? AND COALESCE(is_deleting, 0) = 0 ORDER BY id LIMIT 1`, userID).Scan(&id)
	if err != nil {
		return ""
	}
	return id
}

// sameMailboxSQL is a condition on two accounts rows, a and b, that holds when
// they connect to the same mailbox the same way: Gmail or Outlook signed in to
// the same Google or Microsoft account, or IMAP or JMAP with the same login on
// the same server for the same address. An address alone never makes two
// accounts the same mailbox. One address can belong to separate mailboxes,
// such as a Microsoft account and the server the address is hosted on, and a
// mailbox connected in two different ways is the person's choice. A mailbox
// connected once for each address it sends from is a setup people have, so
// IMAP and JMAP count the address too. Accounts saved before Gofer kept the
// Google or Microsoft account ID match by provider and address.
func sameMailboxSQL(a, b string) string {
	auth := func(row string) string { return `COALESCE(NULLIF(` + row + `.auth_method, ''), 'plain')` }
	login := func(row string) string {
		return `COALESCE(NULLIF(TRIM(COALESCE(` + row + `.username, '')), ''), ` + row + `.email_address)`
	}
	imapFamily := func(row string) string {
		return row + `.provider NOT IN ('outlook', 'jmap', 'dav', 'carddav', 'local')`
	}
	address := a + `.email_address = ` + b + `.email_address COLLATE NOCASE`
	return `((` + auth(a) + ` = 'oauth2' AND ` + auth(b) + ` = 'oauth2' AND ` + a + `.provider = ` + b + `.provider AND CASE
			WHEN ` + a + `.provider_account_id != '' AND ` + b + `.provider_account_id != '' THEN ` + a + `.provider_account_id = ` + b + `.provider_account_id
			ELSE ` + a + `.email_address != '' AND ` + a + `.email_address = ` + b + `.email_address COLLATE NOCASE END)
		OR (` + a + `.provider = 'jmap' AND ` + b + `.provider = 'jmap' AND COALESCE(` + a + `.jmap_session_url, '') != ''
			AND ` + a + `.jmap_session_url = ` + b + `.jmap_session_url AND ` + login(a) + ` = ` + login(b) + ` COLLATE NOCASE AND ` + address + `)
		OR (` + auth(a) + ` = 'plain' AND ` + auth(b) + ` = 'plain' AND ` + imapFamily(a) + ` AND ` + imapFamily(b) + `
			AND TRIM(COALESCE(` + a + `.imap_host, '')) != '' AND TRIM(` + a + `.imap_host) = TRIM(COALESCE(` + b + `.imap_host, '')) COLLATE NOCASE
			AND ` + login(a) + ` = ` + login(b) + ` COLLATE NOCASE AND ` + address + `))`
}

// mailboxConnectedTx reports whether another account of accountID's owner,
// not being deleted, connects to the same mailbox the same way
// (sameMailboxSQL). Callers write the account first in tx, so the check sees
// what they wrote and the single writer keeps it atomic.
func mailboxConnectedTx(ctx context.Context, tx *sql.Tx, accountID string) (bool, error) {
	var taken bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts a JOIN accounts other
		ON COALESCE(other.user_id, '') = COALESCE(a.user_id, '') AND other.id != a.id AND COALESCE(other.is_deleting, 0) = 0
		WHERE a.id = ? AND `+sameMailboxSQL("a", "other")+`)`, accountID).Scan(&taken)
	if err != nil {
		return false, fmt.Errorf("check connected mailbox: %w", err)
	}
	return taken, nil
}

// ConnectedMailbox returns the ID and provider of the owner's account, not
// being deleted, that connects to the mailbox req describes the same way
// (sameMailboxSQL), or "" when there is none. req needs only the provider,
// the provider's account ID, the sign-in method, the address, the login and
// the IMAP or JMAP server.
func (s *AccountStore) ConnectedMailbox(ctx context.Context, owner string, req *models.CreateAccountRequest) (id, provider string, err error) {
	err = s.db.Read().QueryRowContext(ctx, `
		WITH a(provider, provider_account_id, auth_method, email_address, username, imap_host, jmap_session_url) AS (VALUES (?, ?, ?, ?, ?, ?, ?))
		SELECT other.id, other.provider FROM a JOIN accounts other ON other.user_id = ? AND COALESCE(other.is_deleting, 0) = 0
		WHERE `+sameMailboxSQL("a", "other")+`
		ORDER BY other.id LIMIT 1`,
		strings.TrimSpace(req.Provider), strings.TrimSpace(req.ProviderAccountID), strings.TrimSpace(req.AuthMethod), strings.TrimSpace(req.EmailAddress),
		strings.TrimSpace(req.Username), strings.TrimSpace(req.IMAPHost), strings.TrimSpace(req.JMAPSessionURL), owner).Scan(&id, &provider)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("find connected mailbox: %w", err)
	}
	return id, provider, nil
}

// accountIDInUse reports whether an account that is not being deleted has id.
func (s *AccountStore) accountIDInUse(ctx context.Context, id string) (bool, error) {
	var inUse bool
	if err := s.db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 0)`, id).Scan(&inUse); err != nil {
		return false, fmt.Errorf("check account id: %w", err)
	}
	return inUse, nil
}

func generateAccountID(email string) string {
	return fmt.Sprintf("acc_%s", strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return '_'
	}, email))
}

func extractInitials(name string) string {
	parts := strings.Fields(name)
	if len(parts) >= 2 {
		return strings.ToUpper(firstRune(parts[0]) + firstRune(parts[1]))
	}
	runes := []rune(name)
	if len(runes) >= 2 {
		return strings.ToUpper(string(runes[:2]))
	}
	return strings.ToUpper(name)
}

func firstRune(s string) string {
	for _, r := range s {
		return string(r)
	}
	return ""
}

func generateColor(id string) string {
	colors := []string{"#3b82f6", "#8b5cf6", "#ec4899", "#f97316", "#14b8a6", "#6366f1"}
	h := 0
	for _, c := range id {
		h = h*31 + int(c)
	}
	return colors[abs(h)%len(colors)]
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
