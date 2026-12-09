package config

import (
	"context"
	"fmt"

	mailtransport "github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// IdentitySMTPConfig is the configuration for sending through an identity's
// own SMTP server, with the instance's security exceptions applied. It logs
// in as the identity's SMTP username, or its address when that is empty.
func (s *AccountStore) IdentitySMTPConfig(ctx context.Context, identity models.Identity) (*models.AccountConfig, error) {
	if !identity.HasOwnSMTP() {
		return nil, fmt.Errorf("identity %s has no SMTP server of its own", identity.ID)
	}
	if err := s.CheckAccountServer(ctx, identity.AccountID, identity.SMTPHost); err != nil {
		return nil, err
	}
	owner, err := s.accountOwner(ctx, identity.AccountID, "")
	if err != nil {
		return nil, fmt.Errorf("find the identity's account: %w", err)
	}
	cfg := &models.AccountConfig{
		AccountID:    identity.AccountID,
		Provider:     "imap",
		SMTPHost:     identity.SMTPHost,
		SMTPPort:     identity.SMTPPort,
		Username:     identity.Email,
		SmtpUsername: identity.SMTPUsername,
		AuthMethod:   "plain",
	}
	// An identity's own server is reached the way its account's are.
	if cfg.Proxy, err = s.AccountProxy(ctx, identity.AccountID); err != nil {
		return nil, err
	}
	cfg.SMTPAllowPlaintext, err = policy.PlaintextTransportAllowed(ctx, s.policyDB, owner, "smtp", cfg.SMTPHost, cfg.SMTPPort)
	if err != nil {
		return nil, fmt.Errorf("check SMTP security exception: %w", err)
	}
	if cfg.SMTPTLSMode, err = mailtransport.RequireTLSModeWithPlaintext("SMTP", identity.SMTPTLSMode, cfg.SMTPAllowPlaintext); err != nil {
		return nil, err
	}
	if cfg.SMTPAllowPrivate, err = policy.PrivateTargetAllowed(ctx, s.policyDB, owner, "smtp", cfg.SMTPHost, cfg.SMTPPort); err != nil {
		return nil, fmt.Errorf("check SMTP private target exception: %w", err)
	}
	return cfg, nil
}
