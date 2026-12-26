package mailauth

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

const (
	sharedReadWrite = "https://graph.microsoft.com/Mail.ReadWrite.Shared"
	sharedSend      = "https://graph.microsoft.com/Mail.Send.Shared"
	consumerTenant  = "9188040d-6c67-4c5b-b112-36a304b66dad"
)

func withSharedMailScopes(scopes []string, shared bool) []string {
	if !shared {
		return scopes
	}
	return append(scopes[:len(scopes):len(scopes)], sharedReadWrite, sharedSend)
}

func sharedMailGranted(scopes string) bool {
	return ownedGraphHasScopes(scopes, sharedReadWrite, sharedSend)
}

// Old grants may already contain both permissions. Record Gofer's opt-in
// separately in the local grant snapshot. Quotes cannot occur in an OAuth
// scope token (RFC 6749 section 3.3). Never request this marker from Graph.
const sharedOptIn = `"gofer:shared-mail"`

func sharedMailEnabled(grant string) bool {
	return ownedGraphHasScopes(grant, sharedOptIn, sharedReadWrite, sharedSend)
}

// SharedMailGranted checks both permissions and the tenant of the already
// verified sign-in. Personal accounts and missing tenants fail closed.
func (info MicrosoftAccountInfo) SharedMailGranted(token *oauth2.Token) bool {
	tenant, err := uuid.Parse(info.TenantID)
	scopes, _ := token.Extra("scope").(string)
	return err == nil && tenant != uuid.Nil && tenant.String() != consumerTenant && sharedMailGranted(scopes)
}

// MicrosoftGrantScopes records shared consent only after explicit opt-in.
// Microsoft can return previously granted permissions on an ordinary login.
func MicrosoftGrantScopes(scopes string, shared bool) string {
	shared = shared && sharedMailGranted(scopes)
	var kept []string
	for _, scope := range strings.Fields(scopes) {
		key := ownedScopeKey(scope)
		if key != sharedOptIn && (shared || (key != ownedScopeKey(sharedReadWrite) && key != ownedScopeKey(sharedSend))) {
			kept = append(kept, scope)
		}
	}
	if shared {
		kept = append(kept, sharedOptIn)
	}
	return strings.Join(kept, " ")
}

// MicrosoftSharedEnabled reports the delegated grant of this account only.
func (m *Service) MicrosoftSharedEnabled(ctx context.Context, id string) bool {
	if m == nil {
		return false
	}
	found, scopes, err := m.microsoftMailGrant(ctx, id)
	return err == nil && found && sharedMailEnabled(scopes)
}

// MicrosoftSharedEnabled reports the grant bound to the current owner and
// provider subject, even when the cached access token is for another service.
func (s *UserCredentials) MicrosoftSharedEnabled(ctx context.Context, owner, id string) bool {
	found, scopes, err := s.microsoftMailGrant(ctx, owner, id)
	return err == nil && found && sharedMailEnabled(scopes)
}

// MicrosoftSharedEnabled binds the delegated grant to this mailbox session.
func (s *UserAccountCredentials) MicrosoftSharedEnabled(ctx context.Context, id string) bool {
	return id == s.id && s.purpose == userCredentialMailbox && s.credentials.MicrosoftSharedEnabled(ctx, s.owner, id)
}

// A mail refresh can return only the personal permissions. Stop requesting
// the shared scopes until another explicit opt-in, keeping other grants.
func lostSharedMailGrant(requested []string, token *oauth2.Token) bool {
	if token == nil || !sharedMailGranted(strings.Join(requested, " ")) {
		return false
	}
	granted, _ := token.Extra("scope").(string)
	return !sharedMailGranted(granted)
}

// If Microsoft withdraws shared consent, personal sync must still run.
// Only a refused grant can be retried with the ordinary mail permissions.
func refreshMicrosoftMail(ctx context.Context, cfg *oauth2.Config, refresh string, scopes []string) (*oauth2.Token, error) {
	token, err := refreshTokenForScopes(ctx, cfg, refresh, scopes)
	var failure *OAuthTokenError
	if sharedMailGranted(strings.Join(scopes, " ")) && errors.As(err, &failure) && failure.Status == 400 {
		return refreshTokenForScopes(ctx, cfg, refresh, microsoftGraphMailScopes())
	}
	return token, err
}
