package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"golang.org/x/oauth2"
)

func (h *Handler) handleUserAccountOAuthAuthorize(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), 400)
		return
	}
	provider := strings.TrimSpace(r.FormValue("provider"))
	if _, err := h.userCredentials.AccountAuthorizationURL(provider, "", false, false); err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), 400)
		return
	}
	owner := h.userID(r.Context())
	form := map[string]string{"provider": provider, "email_address": strings.TrimSpace(r.FormValue("email_address")), "display_name": r.FormValue("display_name"), "sender_name": accountSenderNameFromForm(r), "flow_action": accountOAuthFlowAction(r.FormValue("flow_action")), "return_to": accountOAuthReturnPath(r.FormValue("return_to"))}
	addProxyChoiceToFlow(r, form)
	// Refuse a provider or address the allowed mail lists leave out before
	// sending the person to sign in.
	if code := h.oauthMailAllowlistFailure(r.Context(), owner, provider, form["email_address"]); code != "" {
		http.Redirect(w, r, "/settings/accounts?error="+code, http.StatusSeeOther)
		return
	}
	// Nor is anyone sent to sign in for an account they can't add.
	if form["flow_action"] != "reconnect" {
		if err := h.userAccounts.CheckAccountLimit(r.Context(), owner); config.IsAccountLimitError(err) {
			http.Redirect(w, r, "/settings/accounts?error=account_limit", http.StatusSeeOther)
			return
		} else if err != nil {
			log.Printf("routed mailbox OAuth: %v", err)
			http.Redirect(w, r, "/settings/accounts?error=create_failed", http.StatusSeeOther)
			return
		}
	}
	if form["flow_action"] == "reconnect" {
		// Reconnect forms name their account. Pages from before they did name
		// only the provider and address, which several accounts can share, so
		// such a form is refused then rather than guessed. Resolve once and
		// bind the ID and subject into central flow state.
		var id string
		err := h.userAccounts.WithUser(r.Context(), owner, func(_ *config.AccountStore, db *storage.DB) error {
			if accountID := strings.TrimSpace(r.FormValue("account_id")); accountID != "" {
				return db.Read().QueryRowContext(r.Context(), `SELECT id FROM accounts WHERE id=? AND user_id=? AND provider=? AND auth_method='oauth2' AND COALESCE(is_deleting,0)=0`, accountID, owner, provider).Scan(&id)
			}
			rows, err := db.Read().QueryContext(r.Context(), `SELECT id FROM accounts WHERE user_id=? AND provider=? AND email_address=? COLLATE NOCASE AND auth_method='oauth2' AND COALESCE(is_deleting,0)=0 LIMIT 2`, owner, provider, form["email_address"])
			if err != nil {
				return err
			}
			defer rows.Close()
			var found []string
			for rows.Next() {
				var candidate string
				if err := rows.Scan(&candidate); err != nil {
					return err
				}
				found = append(found, candidate)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if len(found) != 1 {
				return sql.ErrNoRows
			}
			id = found[0]
			return nil
		})
		if err != nil {
			userAccountError(w, r, err)
			return
		}
		data, err := h.userEditData(r.Context(), owner, id)
		if err != nil {
			userAccountError(w, r, err)
			return
		}
		form["account_id"], form["provider_account_id"] = id, data.ProviderAccountID
	}
	outlook := provider == providers.ProviderOutlook && form["account_id"] != ""
	enabled := outlook && h.userCredentials.MicrosoftSharedEnabled(r.Context(), owner, form["account_id"])
	if enabled {
		form["shared_mail_enabled"] = "true"
	}
	shared := outlook && outlookSharedReconnect(r, enabled)
	if shared {
		form["shared_mail"] = "true"
	}
	proxyCtx, err := h.oauthFlowProxyContext(r.Context(), owner, form)
	if err != nil {
		http.Redirect(w, r, "/settings/accounts?error=proxy_unavailable", http.StatusSeeOther)
		return
	}
	deviceCode := provider == providers.ProviderOutlook && h.userCredentials.UsesMicrosoftDeviceCode()
	sendOverSMTP := false
	if deviceCode && form["account_id"] != "" {
		// Only the mail access button asks for more than the grant allows.
		if sendOverSMTP, err = h.userCredentials.MicrosoftReconnectAsksSMTP(r.Context(), owner, form["account_id"], r.FormValue("mail_access") == "1"); err != nil {
			log.Printf("routed mailbox OAuth authorize: %v", err)
			http.Redirect(w, r, "/settings/accounts?error=oauth_device_failed", http.StatusSeeOther)
			return
		}
	}
	state, err := h.userCredentials.CreateAccountOAuthFlow(r.Context(), owner, auth.GetSessionToken(r), provider, form)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.could_not_start_account_authorization"), 503)
		return
	}
	if deviceCode {
		if _, err := h.userCredentials.StartMicrosoftDeviceSignIn(proxyCtx, state, owner, auth.GetSessionToken(r), mailauth.MicrosoftMailAccess{SMTP: sendOverSMTP, Shared: shared}); err != nil {
			log.Printf("routed mailbox OAuth authorize: %v", err)
			http.Redirect(w, r, "/settings/accounts?error=oauth_device_failed", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, microsoftDeviceSignInLocation(state), http.StatusSeeOther)
		return
	}
	location, err := h.userCredentials.AccountAuthorizationURL(provider, state, r.FormValue("calendar_access") == "full", shared)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.mailbox_oauth_provider_is_not_configured"), 400)
		return
	}
	redirectFormOutside(w, r, location, http.StatusSeeOther)
}

func (h *Handler) handleUserAccountOAuthCallback(w http.ResponseWriter, r *http.Request, provider string) {
	owner := h.userID(r.Context())
	flow, err := h.userCredentials.ConsumeAccountOAuthFlow(r.Context(), r.URL.Query().Get("state"), owner, auth.GetSessionToken(r), provider)
	if err != nil {
		code := "oauth_invalid_state"
		if errors.Is(err, mailauth.ErrAccountOAuthFlowExpired) {
			code = "oauth_expired_state"
		}
		if errors.Is(err, mailauth.ErrAccountOAuthFlowUserMismatch) || errors.Is(err, mailauth.ErrAccountOAuthFlowSessionMismatch) || errors.Is(err, mailauth.ErrAccountOAuthFlowProviderMismatch) {
			code = "oauth_session_mismatch"
		}
		http.Redirect(w, r, "/settings/accounts?error="+code, http.StatusSeeOther)
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		failure := "oauth_no_code"
		if strings.TrimSpace(r.URL.Query().Get("error")) != "" {
			failure = outlookSignInRefused(provider, flow)
		}
		http.Redirect(w, r, "/settings/accounts?error="+failure, http.StatusSeeOther)
		return
	}
	ctx, err := h.oauthFlowProxyContext(r.Context(), owner, flow.FormData)
	if err != nil {
		http.Redirect(w, r, "/settings/accounts?error=proxy_unavailable", http.StatusSeeOther)
		return
	}
	location := h.finishUserAccountOAuth(w, ctx, owner, provider, flow, func(ctx context.Context) (*models.CreateAccountRequest, *oauth2.Token, error) {
		return h.userCredentials.ExchangeMailboxCode(ctx, provider, code, flow.FormData["shared_mail"] == "true")
	})
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// finishUserAccountOAuth saves the mailbox a consumed flow authorized and
// returns where to send the browser. grant obtains the provider token and the
// mailbox identity it belongs to.
func (h *Handler) finishUserAccountOAuth(w http.ResponseWriter, ctx context.Context, owner, provider string, flow *mailauth.AccountOAuthFlow, grant func(context.Context) (*models.CreateAccountRequest, *oauth2.Token, error)) string {
	failure := "create_failed"
	err := h.userCredentials.WithMailboxSetup(ctx, owner, func(ctx context.Context) error {
		complete := func() error {
			failure = "oauth_exchange_failed"
			req, token, err := grant(ctx)
			if err != nil {
				return err
			}
			shared := flow.FormData["shared_mail"] == "true"
			id := flow.FormData["account_id"]
			// Signing an account in again is bound to its Google or Microsoft
			// account, checked below, and that account's address may have
			// changed since. Otherwise it must be the address asked for.
			failure = "oauth_email_mismatch"
			if email := strings.TrimSpace(flow.FormData["email_address"]); (id == "" || flow.FormData["provider_account_id"] == "") && email != "" && !strings.EqualFold(email, strings.TrimSpace(req.EmailAddress)) {
				return errors.New("authorized mailbox email does not match requested email")
			}
			if code := h.oauthMailAllowlistFailure(ctx, owner, provider, req.EmailAddress); code != "" {
				failure = code
				return errors.New("the allowed mail lists refuse this mailbox")
			}
			failure = "oauth_identity_mismatch"
			if id != "" && req.ProviderAccountID != flow.FormData["provider_account_id"] {
				return errors.New("authorized provider identity does not match reconnect mailbox")
			}
			if name := strings.TrimSpace(flow.FormData["display_name"]); name != "" {
				req.DisplayName = name
			}
			failure = "create_failed"
			if id == "" {
				id, err = h.userAccounts.FindOAuthAccount(ctx, owner, provider, req.ProviderAccountID, req.EmailAddress)
				if err != nil {
					return err
				}
			}
			created := id == ""
			if created {
				req.ProxyID = flow.FormData["proxy"]
				req.SenderName = flow.FormData["sender_name"]
				account, err := h.userAccounts.CreateAccount(ctx, owner, req)
				if err != nil {
					var pending *config.PendingAccountCreationError
					if errors.As(err, &pending) {
						w.Header().Set("X-Gofer-Account-ID", pending.AccountID)
					}
					if config.IsAccountLimitError(err) {
						failure = "account_limit"
					}
					return err
				}
				id = account.ID
			}
			w.Header().Set("X-Gofer-Account-ID", id)
			return h.userStorage.WithAccountActivityForUser(ctx, owner, id, func() error {
				// Missing credentials fail closed in provider workers. If this save
				// fails, the persisted mailbox is recoverable by authorizing the same
				// identity again; neither success nor worker startup is reported.
				failure = "oauth_store_failed"
				var expires *time.Time
				if !token.Expiry.IsZero() {
					expires = &token.Expiry
				}
				scopes, _ := token.Extra("scope").(string)
				oauthProvider := providers.OAuthGoogle
				if provider == providers.ProviderOutlook {
					oauthProvider = providers.OAuthMicrosoft
					scopes = mailauth.MicrosoftGrantScopes(scopes, shared)
				}
				if err := h.userCredentials.UpsertForUser(ctx, owner, id, oauthProvider, req.ProviderAccountID, token.AccessToken, token.RefreshToken, token.TokenType, expires, scopes); err != nil {
					return err
				}
				failure = "oauth_metadata_failed"
				if provider == providers.ProviderOutlook && !shared && !created {
					// Stop offering the old senders before waking sync. The prior
					// grant may still be cached in an open compose form.
					if err := h.userStorage.WithUser(ctx, owner, func(db *storage.DB) error {
						_, err := db.MarkOutlookConsentMissing(ctx, id)
						return err
					}); err != nil {
						return err
					}
				}
				if err := h.userAccounts.UpdateOAuthSignIn(ctx, owner, id, req); err != nil {
					return err
				}
				if !created {
					if _, _, err := h.resolveImportedLogin(ctx, owner, id, storage.ImportedLoginSignIn); err != nil {
						log.Printf("routed mailbox OAuth callback: turn on imported services for %s: %v", id, err)
					}
				}
				failure = "oauth_sync_failed"
				if created {
					return h.userAccountHooks.Created(ctx, id)
				}
				return h.userAccountHooks.Updated(ctx, id)
			})
		}
		if id := flow.FormData["account_id"]; id != "" {
			// Deletion drains the entire reconnect, but provider HTTP holds no
			// user DB lease and another owner can use a one-slot cache meanwhile.
			return h.userStorage.WithAccountActivityForUser(ctx, owner, id, complete)
		}
		return complete()
	})
	if err != nil {
		log.Printf("routed mailbox OAuth callback: %v", err)
		return "/settings/accounts?error=" + failure
	}
	return accountOAuthSuccessRedirect(flow.FormData)
}

// oauthMailAllowlistFailure is the error code for a Gmail or Outlook mailbox
// the account types or the allowed mail lists refuse, or "" when they let
// it in. An address not known yet is checked once the provider names it.
func (h *Handler) oauthMailAllowlistFailure(ctx context.Context, owner, provider, email string) string {
	list, err := policy.MailAllowlistForUser(ctx, h.mailAllowlistDB(), owner)
	if err != nil {
		log.Printf("routed mailbox OAuth: %v", err)
		return "create_failed"
	}
	if list.CheckType(provider) != nil {
		return "account_type"
	}
	if list.CheckProvider(provider) != nil {
		return "mail_allowlist_provider"
	}
	if strings.TrimSpace(email) != "" && list.CheckAddress(email) != nil {
		return "mail_allowlist_domain"
	}
	return ""
}
