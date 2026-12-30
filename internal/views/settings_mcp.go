package views

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// MCPSettingsData is what Settings > Advanced > AI access shows.
type MCPSettingsData struct {
	// Enabled is whether the user may use AI access (mcpAllowed).
	Enabled  bool
	Endpoint string
	Scopes   []string
	// Mailboxes are the user's mailboxes, to limit a new token to some.
	Mailboxes []MCPMailboxChoice
	Tokens    []MCPTokenRow
	// Grants are the apps let in through OAuth.
	Grants []MCPGrantRow
	// Created is a token just made, shown this once.
	Created *MCPCreatedToken
	// Form is what the dialog that makes a token holds.
	Form  MCPTokenForm
	Error string
	// VerifyURL, when set, is where the user must verify it's them before
	// making a token; the form to make one waits until then.
	VerifyURL string
	// CreateCSRF proves a request to make a token came from this page.
	CreateCSRF string
}

// MCPCreatedToken is a token just made.
type MCPCreatedToken struct {
	Name      string
	Token     string
	ExpiresAt *time.Time
}

// MCPTokenForm is the dialog that makes or changes a token: open again, with what was
// chosen and what to fix, when a try failed.
type MCPTokenForm struct {
	Open     bool
	Name     string
	Lifetime string
	// Scopes are those chosen; nil starts with reading mail.
	Scopes []string
	// Mailboxes are the keys of those ticked; nil is every mailbox.
	Mailboxes []string
	Error     string
}

// Scope reports whether the form has scope ticked.
func (f MCPTokenForm) Scope(scope string) bool {
	if f.Scopes == nil {
		return mcpScopeDefault(scope)
	}
	return slices.Contains(f.Scopes, scope)
}

// MCPMailboxChoice is one mailbox a token can be limited to: an account's
// own mail or a shared mailbox it opens.
type MCPMailboxChoice struct {
	Key     string
	Label   string
	Account string
	Shared  bool
	// Removed is a mailbox a token has that is no longer in Gofer.
	Removed bool
}

// MCPGrantRow is one app let in through OAuth.
type MCPGrantRow struct {
	ID         string
	ClientName string
	Scopes     []string
	// Mailboxes names the mailboxes it may reach; none for all.
	Mailboxes  []string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	// RevokeCSRF proves a request to revoke it came from this page.
	RevokeCSRF string
}

// MCPTokenRow is one token in the list.
type MCPTokenRow struct {
	ID         string
	Name       string
	Hint       string
	Scopes     []string
	Mailboxes  []string
	Kind       string
	CreatedAt  time.Time
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
	Revoked    bool
	Expired    bool
	// Edit is what the dialog that changes it holds, and EditMailboxes the
	// mailboxes it offers, those of the token that were removed included.
	Edit          MCPTokenForm
	EditMailboxes []MCPMailboxChoice
	// RevokeCSRF, EditCSRF and RemoveCSRF prove a request to revoke, change
	// or remove it came from this page.
	RevokeCSRF string
	EditCSRF   string
	RemoveCSRF string
}

// mcpMailboxSummary says which mailboxes a token or app may reach.
func mcpMailboxSummary(ctx context.Context, labels []string) string {
	if len(labels) == 0 {
		return i18n.T(ctx, "settings.mcp.mailboxes_all")
	}
	return strings.Join(labels, ", ")
}

// mcpScopeSummary names what a token or app may do, as people see it.
func mcpScopeSummary(ctx context.Context, scopes []string) string {
	labels := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		labels = append(labels, mcpScopeLabel(ctx, scope))
	}
	return strings.Join(labels, " · ")
}

func mcpScopeLabel(ctx context.Context, scope string) string {
	return i18n.T(ctx, "settings.mcp.scope."+scope)
}

func mcpScopeDescription(ctx context.Context, scope string) string {
	return i18n.T(ctx, "settings.mcp.scope."+scope+".description")
}

// mcpScopeDefault says which scopes a new token starts with: reading mail
// only, so that sending, deleting and changing accounts are chosen on purpose.
func mcpScopeDefault(scope string) bool { return scope == "mail.read" }

func mcpDate(ctx context.Context, t time.Time) string { return i18n.Dates(ctx).Date(t) }

// mcpTokenExpiryNote says when the token being changed expires, which can't
// be changed.
func mcpTokenExpiryNote(ctx context.Context, row MCPTokenRow) string {
	if row.ExpiresAt == nil {
		return i18n.T(ctx, "settings.mcp.edit_no_expiry")
	}
	return i18n.T(ctx, "settings.mcp.edit_expiry", "date", mcpDate(ctx, *row.ExpiresAt))
}

func mcpTokenStatus(ctx context.Context, row MCPTokenRow) string {
	switch {
	case row.Revoked:
		return i18n.T(ctx, "settings.mcp.revoked")
	case row.Expired:
		return i18n.T(ctx, "settings.mcp.expired")
	case row.LastUsedAt != nil:
		return i18n.T(ctx, "settings.mcp.last_used", "date", mcpDate(ctx, *row.LastUsedAt))
	default:
		return i18n.T(ctx, "settings.mcp.never_used")
	}
}
