package handler

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// A policy chooses the ways people can sign in (policy.SignInMethods)
// among the ways this server offers, with a checkbox for each, as
// admin_policy_options.go describes.

// adminSignInWays are the ways to sign in this server offers, in the order
// the console lists them.
func (h *Handler) adminSignInWays(ctx context.Context) []adminOption {
	ways := []adminOption{
		{policy.SignInPassword, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodPassword, "")},
		{policy.SignInPasskey, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodPasskey, "")},
	}
	if h.auth.HasGoogleLogin() {
		ways = append(ways, adminOption{policy.SignInGoogle, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodFederatedGoogle, "")})
	}
	if h.auth.HasMicrosoftLogin() {
		ways = append(ways, adminOption{policy.SignInMicrosoft, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodFederatedMicrosoft, "")})
	}
	if h.auth.HasOIDCLogin() {
		ways = append(ways, adminOption{policy.SignInOIDC, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodFederatedOIDC, h.auth.OIDCLoginName())})
	}
	if h.auth.HasMailLogin() {
		ways = append(ways, adminOption{policy.SignInMail, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodMailPassword, "")})
	}
	return ways
}

// adminCantSignInNote is the row's note: how many people can't sign in
// because of the policy, leading to them on the Users page.
func adminCantSignInNote(ctx context.Context, row *views.AdminPolicySetting, count int) {
	if count == 0 {
		return
	}
	row.Note = i18n.N(ctx, "admin.sign_in_methods.cant_sign_in", count, "count", i18n.Number(ctx, count))
	row.NoteHref = views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionCantSignIn)}.Path(1)
}

// adminNamedSignInMethodsRow notes on a named policy's sign-in methods row
// how many people can't sign in because of it.
func (h *Handler) adminNamedSignInMethodsRow(ctx context.Context, actor admin.Actor, policyID string, row *views.AdminPolicySetting) error {
	counts, err := h.auth.CantSignInByPolicy(ctx, actor.UserID)
	if err != nil {
		return err
	}
	adminCantSignInNote(ctx, row, counts[policyID])
	return nil
}
