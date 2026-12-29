package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	mailtransport "github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

var (
	// ErrMailLoginServerExists means the domain already has a mail server.
	ErrMailLoginServerExists = errors.New("the domain already has a mail server people sign in with")
	// ErrMailLoginServerNotFound means the domain has no mail server any
	// more.
	ErrMailLoginServerNotFound = errors.New("the domain has no mail server people sign in with")
)

// MailLoginServerField is the part of a mail server that isn't right.
type MailLoginServerField string

const (
	MailLoginServerDomain   MailLoginServerField = "domain"
	MailLoginServerProvider MailLoginServerField = "provider"
	MailLoginServerIMAP     MailLoginServerField = "imap"
	MailLoginServerSMTP     MailLoginServerField = "smtp"
	MailLoginServerJMAP     MailLoginServerField = "jmap"
	MailLoginServerUsername MailLoginServerField = "username"
	MailLoginServerGroup    MailLoginServerField = "group"
)

// MailLoginServerInvalidError says which part of a mail server isn't right.
type MailLoginServerInvalidError struct{ Field MailLoginServerField }

func (e *MailLoginServerInvalidError) Error() string {
	return "the mail server's " + string(e.Field) + " isn't valid"
}

// The ways a mail server's usernames are made from the address.
const (
	MailUsernameAddress = "address"
	MailUsernameLocal   = "local"
)

// MailLoginServer is the mail server an administrator approved for the
// addresses of a domain. A mailbox there can be made someone's login account
// without the permission to change mail security, since the password of
// whoever types its address goes where that administrator decided.
type MailLoginServer struct {
	Domain string
	// Provider is "imap", which has the IMAP and SMTP fields, or "jmap",
	// which has JMAPSessionURL.
	Provider       string
	IMAPHost       string
	IMAPPort       int
	IMAPTLSMode    string
	SMTPHost       string
	SMTPPort       int
	SMTPTLSMode    string
	JMAPSessionURL string
	// UsernameFormat is MailUsernameAddress or MailUsernameLocal.
	UsernameFormat string
	// NewPeople lets anyone with a mailbox on the server become a new person
	// by signing in with it, put in the group with NewPeopleGroupID, "" for
	// none.
	NewPeople        bool
	NewPeopleGroupID string
}

// Server is where the passwords of the domain's addresses go, for the
// activity.
func (server MailLoginServer) Server() string {
	return MailLogin{IMAPHost: server.IMAPHost, IMAPPort: server.IMAPPort, JMAPSessionURL: server.JMAPSessionURL}.Server()
}

// Username is address's username on the server.
func (server MailLoginServer) Username(address string) string {
	address = strings.TrimSpace(address)
	if at := strings.LastIndex(address, "@"); at > 0 && server.UsernameFormat == MailUsernameLocal {
		return address[:at]
	}
	return address
}

// Has reports whether login is its address's own mailbox on the server. With
// any other username it could be someone else's, whose password would then
// sign in under this address. An IMAP server has to match with its port and
// encryption, and a JMAP one by its address without the path, which the
// server chooses.
func (server MailLoginServer) Has(login MailLogin) bool {
	if mailLoginDomain(login.Address) != server.Domain || login.Provider != server.Provider || !strings.EqualFold(login.Username, server.Username(login.Address)) {
		return false
	}
	if server.Provider == providers.ProviderJMAP {
		approved, used := jmapOrigin(server.JMAPSessionURL), jmapOrigin(login.JMAPSessionURL)
		return approved != "" && approved == used
	}
	return sameMailHost(server.IMAPHost, login.IMAPHost) && server.IMAPPort == login.IMAPPort && server.IMAPTLSMode == login.IMAPTLSMode
}

// SameServer reports whether login signs in on the same server as other, with
// the same username and encryption.
func (login MailLogin) SameServer(other MailLogin) bool {
	if login.Provider != other.Provider || login.Username != other.Username {
		return false
	}
	if login.Provider == providers.ProviderJMAP {
		return login.JMAPSessionURL == other.JMAPSessionURL
	}
	return sameMailHost(login.IMAPHost, other.IMAPHost) && login.IMAPPort == other.IMAPPort && login.IMAPTLSMode == other.IMAPTLSMode
}

func sameMailHost(a, b string) bool {
	a, b = cleanMailHost(a), cleanMailHost(b)
	return a != "" && a == b
}

func cleanMailHost(host string) string {
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(host), "["), "]")
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// jmapOrigin is the scheme, host and port of a JMAP address, or "" when it
// isn't one.
func jmapOrigin(address string) string {
	parsed, err := url.Parse(strings.TrimSpace(address))
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	scheme, port := strings.ToLower(parsed.Scheme), parsed.Port()
	switch {
	case scheme != "https" && scheme != "http":
		return ""
	case port == "" && scheme == "https":
		port = "443"
	case port == "":
		port = "80"
	}
	return scheme + "://" + cleanMailHost(parsed.Hostname()) + ":" + port
}

// mailLoginDomain is the domain of address, or "" when it has none.
func mailLoginDomain(address string) string {
	address = normalizeLoginIdentifier(address)
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return ""
	}
	return strings.TrimSuffix(address[at+1:], ".")
}

// NormalizeMailLoginServer cleans server and checks every part of it. A JMAP
// server given by its name alone is found over HTTPS at the usual place. What
// isn't right is a MailLoginServerInvalidError. It asks no server.
func NormalizeMailLoginServer(server MailLoginServer) (MailLoginServer, error) {
	invalid := func(field MailLoginServerField) (MailLoginServer, error) {
		return MailLoginServer{}, &MailLoginServerInvalidError{Field: field}
	}
	clean := MailLoginServer{Provider: server.Provider, UsernameFormat: server.UsernameFormat, NewPeople: server.NewPeople}
	if server.NewPeople {
		clean.NewPeopleGroupID = strings.TrimSpace(server.NewPeopleGroupID)
	}
	var err error
	clean.Domain, err = storage.NormalizeMailAllowlistEntry(storage.MailAllowlistDomain, strings.TrimSuffix(strings.TrimSpace(server.Domain), "."))
	if err != nil || strings.HasPrefix(clean.Domain, "*.") {
		return invalid(MailLoginServerDomain)
	}
	if clean.UsernameFormat != MailUsernameAddress && clean.UsernameFormat != MailUsernameLocal {
		return invalid(MailLoginServerUsername)
	}
	switch server.Provider {
	case providers.ProviderIMAP:
		if clean.IMAPHost, clean.IMAPPort, clean.IMAPTLSMode, err = normalizeMailTransport("IMAP", server.IMAPHost, server.IMAPPort, server.IMAPTLSMode); err != nil {
			return invalid(MailLoginServerIMAP)
		}
		if clean.SMTPHost, clean.SMTPPort, clean.SMTPTLSMode, err = normalizeMailTransport("SMTP", server.SMTPHost, server.SMTPPort, server.SMTPTLSMode); err != nil {
			return invalid(MailLoginServerSMTP)
		}
	case providers.ProviderJMAP:
		address := strings.TrimSpace(server.JMAPSessionURL)
		if address != "" && !strings.Contains(address, "://") {
			address = "https://" + address
			if !strings.Contains(strings.TrimPrefix(address, "https://"), "/") {
				address += "/.well-known/jmap"
			}
		}
		parsed, err := url.Parse(address)
		if err != nil || parsed.User != nil || jmapOrigin(address) == "" {
			return invalid(MailLoginServerJMAP)
		}
		if _, err := storage.NormalizeMailAllowlistEntry(storage.MailAllowlistServer, parsed.Hostname()); err != nil {
			return invalid(MailLoginServerJMAP)
		}
		clean.JMAPSessionURL = parsed.String()
	default:
		return invalid(MailLoginServerProvider)
	}
	return clean, nil
}

func normalizeMailTransport(protocol, host string, port int, mode string) (string, int, string, error) {
	host, err := storage.NormalizeMailAllowlistEntry(storage.MailAllowlistServer, cleanMailHost(host))
	if err != nil {
		return "", 0, "", err
	}
	if strings.HasPrefix(host, "*.") || port < 1 || port > 65535 {
		return "", 0, "", errors.New("a mail server needs a name and a port")
	}
	mode, err = mailtransport.RequireTLSModeWithPlaintext(protocol, mode, true)
	return host, port, mode, err
}

// ApprovedMailLoginServer is an approved mail server as the console lists it.
type ApprovedMailLoginServer struct {
	MailLoginServer
	// People is how many people sign in with an address of the domain,
	// wherever their login account is.
	People int
	// Waiting is how many people were set up with an address of the domain
	// and haven't signed in with it yet. They need the server: without one
	// approved, they can't.
	Waiting int
	// NewPeopleGroup is the name of the group new people are put in.
	NewPeopleGroup string
	UpdatedAt      time.Time
}

const mailLoginServerColumns = `domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, jmap_session_url, username_format,
	new_people, COALESCE(new_people_group_id, '')`

func (server *MailLoginServer) scanInto() []any {
	return []any{&server.Domain, &server.Provider, &server.IMAPHost, &server.IMAPPort, &server.IMAPTLSMode,
		&server.SMTPHost, &server.SMTPPort, &server.SMTPTLSMode, &server.JMAPSessionURL, &server.UsernameFormat,
		&server.NewPeople, &server.NewPeopleGroupID}
}

// ListMailLoginServers are the approved mail servers by domain, for an
// administrator who may see the security settings.
func (m *Manager) ListMailLoginServers(ctx context.Context, actorUserID, actorSessionID string) ([]ApprovedMailLoginServer, error) {
	if err := m.RequireAdministratorPermission(ctx, actorUserID, actorSessionID, authz.SecurityRead); err != nil {
		return nil, err
	}
	rows, err := m.db.Read().QueryContext(ctx, `
		SELECT `+mailLoginServerColumns+`, updated_at,
			(SELECT COUNT(*) FROM mail_logins WHERE substr(address_normalized, -length(domain) - 1) = '@' || domain),
			(SELECT COUNT(*) FROM mail_login_setups WHERE substr(address_normalized, -length(domain) - 1) = '@' || domain),
			COALESCE((SELECT name FROM directory_groups WHERE id = new_people_group_id), '')
		FROM mail_login_servers ORDER BY domain`)
	if err != nil {
		return nil, fmt.Errorf("list the mail servers people sign in with: %w", err)
	}
	defer rows.Close()
	var servers []ApprovedMailLoginServer
	for rows.Next() {
		var server ApprovedMailLoginServer
		if err := rows.Scan(append(server.scanInto(), &server.UpdatedAt, &server.People, &server.Waiting, &server.NewPeopleGroup)...); err != nil {
			return nil, fmt.Errorf("read a mail server people sign in with: %w", err)
		}
		servers = append(servers, server)
	}
	return servers, rows.Err()
}

// MailLoginServers are the approved mail servers by domain.
func (m *Manager) MailLoginServers(ctx context.Context) ([]MailLoginServer, error) {
	rows, err := m.db.Read().QueryContext(ctx, `SELECT `+mailLoginServerColumns+` FROM mail_login_servers ORDER BY domain`)
	if err != nil {
		return nil, fmt.Errorf("list the approved mail servers: %w", err)
	}
	defer rows.Close()
	var servers []MailLoginServer
	for rows.Next() {
		var server MailLoginServer
		if err := rows.Scan(server.scanInto()...); err != nil {
			return nil, fmt.Errorf("read an approved mail server: %w", err)
		}
		servers = append(servers, server)
	}
	return servers, rows.Err()
}

// MailLoginServerFor is the mail server approved for address's domain, nil
// when there is none.
func (m *Manager) MailLoginServerFor(ctx context.Context, address string) (*MailLoginServer, error) {
	return queryMailLoginServer(ctx, m.db.Read(), mailLoginDomain(address))
}

func queryMailLoginServer(ctx context.Context, queryer authenticationPolicyQueryer, domain string) (*MailLoginServer, error) {
	var server MailLoginServer
	err := queryer.QueryRowContext(ctx, `SELECT `+mailLoginServerColumns+` FROM mail_login_servers WHERE domain = ?`, domain).Scan(server.scanInto()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the mail server of %s: %w", domain, err)
	}
	return &server, nil
}

// mailLoginApproved reports whether login is on the mail server approved for
// its address.
func mailLoginApproved(ctx context.Context, queryer authenticationPolicyQueryer, login MailLogin) (bool, error) {
	server, err := queryMailLoginServer(ctx, queryer, mailLoginDomain(login.Address))
	return server != nil && server.Has(login), err
}

// AddMailLoginServer approves a mail server for a domain that has none.
func (m *Manager) AddMailLoginServer(ctx context.Context, actorUserID, actorSessionID string, server MailLoginServer) (MailLoginServer, error) {
	server, err := NormalizeMailLoginServer(server)
	if err != nil {
		return MailLoginServer{}, err
	}
	err = m.changeMailLoginServers(ctx, actorUserID, actorSessionID, func(tx *sql.Tx, now time.Time) error {
		if existing, err := queryMailLoginServer(ctx, tx, server.Domain); err != nil {
			return err
		} else if existing != nil {
			return ErrMailLoginServerExists
		}
		if err := m.requireNewPeopleGroup(ctx, tx, actorUserID, actorSessionID, server, nil, now); err != nil {
			return err
		}
		if err := saveMailLoginServer(ctx, tx, server, now); err != nil {
			return err
		}
		return m.auditMailLoginServer(ctx, tx, actorUserID, actorSessionID, "security.mail_login_server_added", server, nil)
	})
	return server, err
}

// ChangeMailLoginServer replaces the mail server of a domain. Login accounts
// already turned on stay as they are: they go on working at the server they
// were turned on for, and at the new one once their owner moves them there.
func (m *Manager) ChangeMailLoginServer(ctx context.Context, actorUserID, actorSessionID string, server MailLoginServer) (MailLoginServer, error) {
	server, err := NormalizeMailLoginServer(server)
	if err != nil {
		return MailLoginServer{}, err
	}
	err = m.changeMailLoginServers(ctx, actorUserID, actorSessionID, func(tx *sql.Tx, now time.Time) error {
		before, err := queryMailLoginServer(ctx, tx, server.Domain)
		if err != nil {
			return err
		}
		if before == nil {
			return ErrMailLoginServerNotFound
		}
		if *before == server {
			return nil
		}
		if err := m.requireNewPeopleGroup(ctx, tx, actorUserID, actorSessionID, server, before, now); err != nil {
			return err
		}
		if err := saveMailLoginServer(ctx, tx, server, now); err != nil {
			return err
		}
		return m.auditMailLoginServer(ctx, tx, actorUserID, actorSessionID, "security.mail_login_server_changed", server, before)
	})
	return server, err
}

// RemoveMailLoginServer takes a domain's mail server away. Login accounts
// already turned on stay on.
func (m *Manager) RemoveMailLoginServer(ctx context.Context, actorUserID, actorSessionID, domain string) error {
	return m.changeMailLoginServers(ctx, actorUserID, actorSessionID, func(tx *sql.Tx, _ time.Time) error {
		server, err := queryMailLoginServer(ctx, tx, domain)
		if err != nil {
			return err
		}
		if server == nil {
			return ErrMailLoginServerNotFound
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM mail_login_servers WHERE domain = ?`, domain); err != nil {
			return fmt.Errorf("remove the mail server of %s: %w", domain, err)
		}
		return m.auditMailLoginServer(ctx, tx, actorUserID, actorSessionID, "security.mail_login_server_removed", *server, nil)
	})
}

// changeMailLoginServers takes the permission to change mail security: it
// decides where people's passwords go.
func (m *Manager) changeMailLoginServers(ctx context.Context, actorUserID, actorSessionID string, change func(*sql.Tx, time.Time) error) error {
	now := m.clock.Now().UTC()
	return m.runSecurityTransition(ctx, SecurityTransitionPolicyChange, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.SecurityChange, now); err != nil {
			return err
		}
		return change(tx, now)
	})
}

func saveMailLoginServer(ctx context.Context, tx *sql.Tx, server MailLoginServer, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO mail_login_servers (domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode,
			jmap_session_url, username_format, new_people, new_people_group_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?)
		ON CONFLICT(domain) DO UPDATE SET provider = excluded.provider,
			imap_host = excluded.imap_host, imap_port = excluded.imap_port, imap_tls_mode = excluded.imap_tls_mode,
			smtp_host = excluded.smtp_host, smtp_port = excluded.smtp_port, smtp_tls_mode = excluded.smtp_tls_mode,
			jmap_session_url = excluded.jmap_session_url, username_format = excluded.username_format,
			new_people = excluded.new_people, new_people_group_id = excluded.new_people_group_id, updated_at = excluded.updated_at`,
		server.Domain, server.Provider, server.IMAPHost, server.IMAPPort, server.IMAPTLSMode,
		server.SMTPHost, server.SMTPPort, server.SMTPTLSMode, server.JMAPSessionURL, server.UsernameFormat,
		server.NewPeople, server.NewPeopleGroupID, now, now); err != nil {
		return fmt.Errorf("save the mail server of %s: %w", server.Domain, err)
	}
	return nil
}

func (m *Manager) auditMailLoginServer(ctx context.Context, tx *sql.Tx, actorUserID, actorSessionID, action string, server MailLoginServer, before *MailLoginServer) error {
	details := func(server MailLoginServer) (map[string]any, error) {
		values := map[string]any{"server": server.Server(), "username": server.UsernameFormat, "new_people": server.NewPeople}
		if server.NewPeopleGroupID != "" {
			group, err := directory.Get(ctx, tx, server.NewPeopleGroupID)
			if err != nil {
				return nil, err
			}
			values["new_people_group"] = group.Name
		}
		if server.Provider == providers.ProviderIMAP {
			values["encryption"] = server.IMAPTLSMode
			values["smtp"] = fmt.Sprintf("%s:%d", server.SMTPHost, server.SMTPPort)
			values["smtp_encryption"] = server.SMTPTLSMode
		}
		return values, nil
	}
	metadata, err := details(server)
	if err != nil {
		return err
	}
	event := audit.Event{
		Action:   action,
		Target:   audit.Target{Kind: auditTargetMailLoginServer, ID: server.Domain, Label: server.Domain},
		Metadata: metadata,
	}
	if before != nil {
		event.Changes = map[string]audit.Change{}
		old, err := details(*before)
		if err != nil {
			return err
		}
		for name, value := range event.Metadata {
			if old[name] != value {
				event.Changes[name] = audit.Change{From: old[name], To: value}
			}
			delete(old, name)
		}
		// What only the other kind of server has.
		for name, value := range old {
			event.Changes[name] = audit.Change{From: value}
		}
	}
	return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, event)
}
