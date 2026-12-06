package handler

import (
	"context"
	"errors"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mailAllowlistRefusal is a mailbox the allowed mail lists stop from
// connecting, and its owner (mail_refusals.go).
type mailAllowlistRefusal struct {
	models.MailAllowlistRefusedAccount
	owner string
}

// mailAllowlistRefusalReason says, for the administrator, which rule a
// mailbox breaks.
func mailAllowlistRefusalReason(ctx context.Context, err error) string {
	var refusal *storage.MailAllowlistError
	if !errors.As(err, &refusal) {
		return err.Error()
	}
	switch refusal.Rule {
	case storage.MailAllowlistDomain:
		return i18n.T(ctx, "auth.allowlist.refused_domain", "domain", refusal.Value)
	case storage.MailAllowlistProvider:
		return i18n.T(ctx, "auth.allowlist.refused_provider", "provider", refusal.Value)
	case storage.MailAllowlistType:
		if refusal.Value == providers.ProviderDAV {
			return i18n.T(ctx, "auth.allowlist.refused_type_dav")
		}
		return i18n.T(ctx, "auth.allowlist.refused_type", "type", storage.AccountTypeName(refusal.Value))
	default:
		return i18n.T(ctx, "auth.allowlist.refused_server", "server", refusal.Value)
	}
}
