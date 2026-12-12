package admin

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/auth"
)

// People lists the people query keeps, a page at a time, as the actor's
// role and scope let them see.
func (s *Service) People(ctx context.Context, actor Actor, query auth.AdministratorUserQuery) (*auth.AdministratorUserPage, error) {
	return s.auth.ListAdministratorUserPage(ctx, actor.UserID, actor.SessionID, query)
}

// Person returns one person's details. Someone the actor can't see is
// auth.ErrAdministratorUserNotFound, the same as someone who doesn't exist.
func (s *Service) Person(ctx context.Context, actor Actor, userID string) (*auth.AdministratorUserDetail, error) {
	return s.auth.GetAdministratorUser(ctx, actor.UserID, actor.SessionID, userID)
}
