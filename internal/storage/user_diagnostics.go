package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

var ErrUserDiagnosticsAccess = errors.New("user diagnostics access denied")

// DiagnosticsActor binds a central administrator to the authentication version
// admitted by middleware. Re-enabling a disabled identity does not restore an
// old request's authority after it has waited for cache capacity.
type DiagnosticsActor struct {
	ID          string
	AuthVersion int64
}

type UserDiagnosticsKind string

const (
	UserDiagnosticsContacts   UserDiagnosticsKind = "contacts"
	UserDiagnosticsLabels     UserDiagnosticsKind = "labels"
	UserDiagnosticsMail       UserDiagnosticsKind = "mail"
	UserDiagnosticsAvatars    UserDiagnosticsKind = "avatars"
	UserDiagnosticsTransports UserDiagnosticsKind = "transports"
	UserDiagnosticsMailboxes  UserDiagnosticsKind = "mailboxes"
	// UserDiagnosticsPolicyUse reads what a policy change could stop for
	// the person (PolicyUse).
	UserDiagnosticsPolicyUse UserDiagnosticsKind = "policy_use"
)

type DiagnosticTransportAccount struct {
	ID, Email, Provider string
	// Username is the login, which the allowed mail lists check for an
	// account with no mail.
	Username                                     string
	IMAPHost, IMAPTLSMode, SMTPHost, SMTPTLSMode string
	IMAPPort, SMTPPort                           int
	JMAPSessionURL                               string
	// CardDAVURL and CalDAVURL are the account's contact and calendar
	// servers, when it syncs them over DAV.
	CardDAVURL, CalDAVURL string
}

type UserDiagnostics struct {
	Contacts     models.ContactAdminStatus
	Labels       models.LabelAdminStatus
	Mail         models.MailOperationsAdminStatus
	Idle         []ConfiguredIdleFolder
	AvatarEmails []string
	Transports   []DiagnosticTransportAccount
	Mailboxes    []AdminMailbox
	PolicyUse    PolicyUse
}

// AdminMailbox is one mail account a person added, as an administrator
// sees it: how it connects and whether it works, never its credentials or
// its mail.
type AdminMailbox struct {
	DiagnosticTransportAccount
	DisplayName string
	SyncEnabled bool
	SyncError   string
	SyncErrorAt *time.Time
	// ProxyID is the account's own proxy choice: "" inherits GroupProxyChain
	// or the owner's policy default, "direct" connects directly, otherwise an
	// outbound proxy's id.
	ProxyID string
	// GroupProxyChain is the proxy choices of the groups around an account
	// that inherits them, nearest group first. Empty when the account chose
	// its own proxy or sits in no group.
	GroupProxyChain []string
	Hidden          bool
	CreatedAt       time.Time
}

func (r *AccountRouting) ValidateDiagnosticsAdministrator(ctx context.Context, actor DiagnosticsActor) error {
	var allowed bool
	err := r.System().Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users
 WHERE id=? AND auth_version=? AND status='active' AND user_type='management'
 AND is_admin=1 AND deletion_pending=0)`, actor.ID, actor.AuthVersion).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrUserDiagnosticsAccess
	}
	return nil
}

// ValidateDiagnosticsAccess permits retained webmail data, including disabled
// owners, only for a current central management administrator. Pending deletion
// is excluded: local files may already be draining or removed.
func (r *AccountRouting) ValidateDiagnosticsAccess(ctx context.Context, actor DiagnosticsActor, owner string) error {
	var allowed bool
	err := r.System().Read().QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM users WHERE id=? AND auth_version=? AND status='active'
  AND user_type='management' AND is_admin=1 AND deletion_pending=0)
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND user_type='webmail'
  AND is_admin=0 AND deletion_pending=0)`, actor.ID, actor.AuthVersion, owner).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrUserDiagnosticsAccess
	}
	return nil
}

// ReadUserDiagnostics copies one owner's diagnostics from an existing store.
// It neither creates unused owners' files nor exposes a database capability to
// administration handlers. A missing file for a known mailbox owner is an error.
func (r *AccountRouting) ReadUserDiagnostics(ctx context.Context, actor DiagnosticsActor, owner string, kind UserDiagnosticsKind) (result UserDiagnostics, err error) {
	if kind != UserDiagnosticsContacts && kind != UserDiagnosticsLabels && kind != UserDiagnosticsMail && kind != UserDiagnosticsAvatars && kind != UserDiagnosticsTransports && kind != UserDiagnosticsMailboxes && kind != UserDiagnosticsPolicyUse {
		return result, errors.New("unknown user diagnostics kind")
	}
	err = r.withDiagnosticsStore(ctx, actor, owner, func(db *DB) error {
		var err error
		switch kind {
		case UserDiagnosticsContacts:
			result.Contacts, err = db.GetContactAdminStatus(ctx, owner)
		case UserDiagnosticsLabels:
			result.Labels, err = db.GetLabelAdminStatus(ctx, owner)
		case UserDiagnosticsMail:
			result.Mail, err = db.ListMailOperationsAdminStatusForUser(ctx, owner)
			if err == nil {
				result.Idle, err = db.ListConfiguredIdleFoldersForUser(ctx, owner)
			}
		case UserDiagnosticsAvatars:
			result.AvatarEmails, err = db.listAdminAvatarEmails(ctx, owner)
		case UserDiagnosticsTransports:
			result.Transports, err = db.listDiagnosticTransports(ctx, owner)
		case UserDiagnosticsMailboxes:
			result.Mailboxes, err = db.ListAdminMailboxes(ctx, owner)
		case UserDiagnosticsPolicyUse:
			result.PolicyUse, err = db.ReadPolicyUse(ctx, owner)
		}
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return UserDiagnostics{}, err
	}
	return result, nil
}

// ReadMailboxTransports reads how owner's mailboxes connect, for checking
// them against the allowed mail lists after the rules change. It needs no
// administrator, opens only a store that exists, and reads nothing for
// someone who can't have mail or is being deleted. A known mailbox owner
// whose store is missing is an error.
func (r *AccountRouting) ReadMailboxTransports(ctx context.Context, owner string) ([]DiagnosticTransportAccount, error) {
	var allowed bool
	if err := r.System().Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND user_type='webmail'
  AND is_admin=0 AND deletion_pending=0)`, owner).Scan(&allowed); err != nil || !allowed {
		return nil, err
	}
	if _, err := os.Lstat(r.stores.userPath(owner)); errors.Is(err, os.ErrNotExist) {
		var accounts bool
		if err := r.System().Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM gofer_account_directory WHERE user_id=? AND state='active')`, owner).Scan(&accounts); err != nil {
			return nil, err
		}
		if !accounts {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %w", ErrAccountRoute, err)
	}
	var transports []DiagnosticTransportAccount
	err := r.withUserStore(ctx, owner, true, func(db *DB) error {
		var err error
		transports, err = db.listDiagnosticTransports(ctx, owner)
		return err
	})
	return transports, err
}

func (db *DB) listDiagnosticTransports(ctx context.Context, owner string) ([]DiagnosticTransportAccount, error) {
	return db.listTransportAccounts(ctx, `AND a.user_id=?`, owner)
}

// listTransportAccounts reads how accounts connect, for matching them with
// mail security exceptions.
func (db *DB) listTransportAccounts(ctx context.Context, filter string, args ...any) ([]DiagnosticTransportAccount, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT a.id,a.email_address,a.provider,COALESCE(a.username,''),
 lower(trim(COALESCE(a.imap_host,''))),COALESCE(a.imap_port,0),lower(trim(COALESCE(a.imap_tls_mode,''))),
 lower(trim(COALESCE(a.smtp_host,''))),COALESCE(a.smtp_port,0),lower(trim(COALESCE(a.smtp_tls_mode,''))),
 COALESCE(a.jmap_session_url,''),
 COALESCE((SELECT c.base_url FROM account_contact_sync_configs c WHERE c.account_id=a.id AND c.provider='carddav' AND c.enabled=1),''),
 COALESCE((SELECT d.base_url FROM account_caldav_configs d WHERE d.account_id=a.id),'')
 FROM accounts a WHERE COALESCE(a.is_deleting,0)=0 `+filter+`
 ORDER BY a.email_address COLLATE NOCASE`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []DiagnosticTransportAccount
	for rows.Next() {
		var account DiagnosticTransportAccount
		if err := rows.Scan(&account.ID, &account.Email, &account.Provider, &account.Username, &account.IMAPHost, &account.IMAPPort, &account.IMAPTLSMode, &account.SMTPHost, &account.SMTPPort, &account.SMTPTLSMode, &account.JMAPSessionURL, &account.CardDAVURL, &account.CalDAVURL); err != nil {
			return nil, err
		}
		result = append(result, account)
	}
	return result, rows.Err()
}

// ListAdminMailboxes reads the mail accounts owner added, Local folders
// left out, in the order they show in Mail.
func (db *DB) ListAdminMailboxes(ctx context.Context, owner string) ([]AdminMailbox, error) {
	transports, err := db.listDiagnosticTransports(ctx, owner)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]DiagnosticTransportAccount, len(transports))
	for _, transport := range transports {
		byID[transport.ID] = transport
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT id, COALESCE(display_name,''), COALESCE(email_sync_enabled,1),
 COALESCE(email_sync_error,''), email_sync_error_at, COALESCE(proxy_id,''), group_id, COALESCE(hidden,0), created_at
 FROM accounts WHERE user_id=? AND COALESCE(is_deleting,0)=0 AND provider != 'local'
 ORDER BY sort_order, id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]AdminMailbox, 0)
	var groupIDs []string
	for rows.Next() {
		var mailbox AdminMailbox
		var id, groupID string
		var errorAt sql.NullTime
		if err := rows.Scan(&id, &mailbox.DisplayName, &mailbox.SyncEnabled, &mailbox.SyncError, &errorAt,
			&mailbox.ProxyID, &groupID, &mailbox.Hidden, &mailbox.CreatedAt); err != nil {
			return nil, err
		}
		transport, ok := byID[id]
		if !ok {
			continue
		}
		mailbox.DiagnosticTransportAccount = transport
		if errorAt.Valid {
			at := errorAt.Time
			mailbox.SyncErrorAt = &at
		}
		result = append(result, mailbox)
		groupIDs = append(groupIDs, groupID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range result {
		if result[i].ProxyID != "" || groupIDs[i] == "" {
			continue
		}
		chain, err := db.GetGroupProxyChain(ctx, owner, groupIDs[i])
		if err != nil {
			return nil, err
		}
		result[i].GroupProxyChain = chain
	}
	return result, nil
}

// withDiagnosticsStore is private: callers receive copied typed results, never a
// database capability. Every diagnostic path shares existing-file admission and
// administrator/owner checks around waits and local reads.
func (r *AccountRouting) withDiagnosticsStore(ctx context.Context, actor DiagnosticsActor, owner string, read func(*DB) error) error {
	return r.withRetainedExistingStore(ctx, owner, func() error { return r.ValidateDiagnosticsAccess(ctx, actor, owner) }, read)
}

// The caller supplies its authority policy. Shared existing-file admission is
// used by administrator diagnostics and trusted startup repair, never by a
// private request to act as a disabled owner.
func (r *AccountRouting) withRetainedExistingStore(ctx context.Context, owner string, guard func() error, read func(*DB) error) error {
	if err := guard(); err != nil {
		return err
	}
	if _, statErr := os.Lstat(r.stores.userPath(owner)); errors.Is(statErr, os.ErrNotExist) {
		var known bool
		if err := r.System().Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM gofer_account_directory WHERE user_id=?) OR EXISTS(SELECT 1 FROM gofer_user_store_directory WHERE user_id=?)`, owner, owner).Scan(&known); err != nil {
			return err
		}
		if known {
			return errors.Join(ErrAccountRoute, statErr)
		}
		return guard()
	} else if statErr != nil {
		return statErr
	}
	return r.withUserStore(ctx, owner, true, func(db *DB) error {
		if err := guard(); err != nil {
			return err
		}
		if err := read(db); err != nil {
			return err
		}
		return guard()
	})
}
