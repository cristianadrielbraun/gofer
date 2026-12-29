package admin

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/auth"
)

// MailLoginServers are the mail servers approved for people to sign in with,
// by address domain.
func (s *Service) MailLoginServers(ctx context.Context, actor Actor) ([]auth.ApprovedMailLoginServer, error) {
	return s.auth.ListMailLoginServers(ctx, actor.UserID, actor.SessionID)
}

// AddMailLoginServer approves a mail server for a domain that has none.
func (s *Service) AddMailLoginServer(ctx context.Context, actor Actor, server auth.MailLoginServer) (auth.MailLoginServer, error) {
	return s.auth.AddMailLoginServer(ctx, actor.UserID, actor.SessionID, server)
}

// ChangeMailLoginServer replaces the mail server of a domain.
func (s *Service) ChangeMailLoginServer(ctx context.Context, actor Actor, server auth.MailLoginServer) (auth.MailLoginServer, error) {
	return s.auth.ChangeMailLoginServer(ctx, actor.UserID, actor.SessionID, server)
}

// RemoveMailLoginServer takes a domain's mail server away.
func (s *Service) RemoveMailLoginServer(ctx context.Context, actor Actor, domain string) error {
	return s.auth.RemoveMailLoginServer(ctx, actor.UserID, actor.SessionID, domain)
}
