package admin

import (
	"context"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// ServiceAccounts lists the service accounts by name.
func (s *Service) ServiceAccounts(ctx context.Context, actor Actor) ([]auth.ServiceAccount, error) {
	return s.auth.ServiceAccounts(ctx, actor.UserID)
}

// ServiceAccount returns one service account and its tokens.
func (s *Service) ServiceAccount(ctx context.Context, actor Actor, id string) (auth.ServiceAccount, []auth.APIToken, error) {
	return s.auth.ServiceAccount(ctx, actor.UserID, id)
}

// CreateServiceAccount makes a service account with role, over the people
// in groupIDs or everyone when there are none.
func (s *Service) CreateServiceAccount(ctx context.Context, actor Actor, name, description string, role authz.Role, groupIDs []string) (auth.ServiceAccount, error) {
	return s.auth.CreateServiceAccount(ctx, auth.CreateServiceAccountOptions{
		ActorUserID: actor.UserID, ActorSessionID: actor.SessionID,
		Name: name, Description: description, Role: role, GroupIDs: groupIDs,
	})
}

// SetServiceAccountDisabled disables a service account, stopping its
// tokens, or enables it again.
func (s *Service) SetServiceAccountDisabled(ctx context.Context, actor Actor, id string, disabled bool) error {
	return s.auth.SetServiceAccountDisabled(ctx, actor.UserID, actor.SessionID, id, disabled)
}

// DeleteServiceAccount deletes a service account and its tokens.
func (s *Service) DeleteServiceAccount(ctx context.Context, actor Actor, id string) error {
	return s.auth.DeleteServiceAccount(ctx, actor.UserID, actor.SessionID, id)
}

// CreateAPIToken makes a token for a service account, lasting lifetime,
// or never expiring when it's zero.
func (s *Service) CreateAPIToken(ctx context.Context, actor Actor, serviceAccountID, name string, lifetime time.Duration) (auth.CreatedAPIToken, error) {
	return s.auth.CreateAPIToken(ctx, auth.CreateAPITokenOptions{
		ActorUserID: actor.UserID, ActorSessionID: actor.SessionID,
		ServiceAccountID: serviceAccountID, Name: name, Lifetime: lifetime,
	})
}

// RevokeAPIToken stops one of a service account's tokens for good.
func (s *Service) RevokeAPIToken(ctx context.Context, actor Actor, serviceAccountID, tokenID string) error {
	return s.auth.RevokeAPIToken(ctx, actor.UserID, actor.SessionID, serviceAccountID, tokenID)
}
