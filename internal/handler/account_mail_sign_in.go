package handler

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// A person chooses one of their mail accounts to sign in to Gofer with, or
// stops using it, from the account's menu in Settings, Accounts.

// accountSettingsPath is Accounts in Settings.
const accountSettingsPath = "/settings/accounts"

// accountMailSignInChanged tells the page that the change was made, with "on"
// or "off": it closes the dialog, says so and shows the accounts again
// (assets/js/settings.js).
const accountMailSignInChanged = "account-mail-sign-in-changed"

func (h *Handler) handleAccountMailSignInDialog(off bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, ok := h.accountMailSignInData(w, r, off)
		if !ok {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.AccountMailSignInDialog(data).Render(r.Context(), w); err != nil {
			log.Printf("render the dialog for signing in with a mail account: %v", err)
		}
	}
}

// accountMailSignInData is the dialog as the account is now. ok is false when
// it can't be read and the request was answered.
func (h *Handler) accountMailSignInData(w http.ResponseWriter, r *http.Request, off bool) (data views.AccountMailSignInData, ok bool) {
	if h.auth == nil || !h.auth.HasMailLogin() {
		http.NotFound(w, r)
		return data, false
	}
	accountID := r.PathValue("id")
	data = views.AccountMailSignInData{Off: off, AccountID: accountID,
		CSRFToken: auth.CSRFToken(r.Context(), http.MethodPost, views.AccountMailSignInPath(accountID, off))}
	factors, err := h.auth.GetSecurityFactorSummary(r.Context(), auth.GetSessionToken(r))
	if err == nil {
		data.NoTwoFactor = !factors.RequiresMFA
		if !factors.StepUpFresh {
			data.VerifyURL = mcpVerifyURL(accountSettingsPath)
		}
		if off {
			err = h.fillMailSignInOff(r.Context(), &data)
		} else {
			err = h.fillMailSignInOn(r.Context(), &data)
		}
	}
	if err != nil {
		log.Printf("load the dialog for signing in with account %s: %v", accountID, err)
		http.Error(w, i18n.T(r.Context(), "admin.user.mail_sign_in.failed"), http.StatusInternalServerError)
		return data, false
	}
	return data, true
}

func (h *Handler) fillMailSignInOff(ctx context.Context, data *views.AccountMailSignInData) error {
	login, err := h.readOwnMailLogin(ctx, h.userID(ctx))
	if err != nil {
		return err
	}
	if login.accountID == "" || login.accountID != data.AccountID {
		data.Refusal = accountMailSignInRefusal(ctx, auth.ErrMailLoginOff)
		return nil
	}
	data.Address, data.OnlyWay = login.Address, login.OnlyWay
	return nil
}

func (h *Handler) fillMailSignInOn(ctx context.Context, data *views.AccountMailSignInData) error {
	owner := h.userID(ctx)
	login, err := h.auth.MailLoginAccount(ctx, owner, data.AccountID)
	if err != nil {
		data.Refusal = accountMailSignInRefusal(ctx, err)
		if data.Refusal == "" {
			return err
		}
		return nil
	}
	data.Address, data.Reference = login.Address, login.Reference()
	data.Server, data.Unencrypted = adminMailSignInServer(ctx, login)
	if current, err := h.auth.MailLoginOf(ctx, owner); err != nil {
		return err
	} else if current != nil && current.AccountID != login.AccountID {
		data.Replaces = current.Address
	}
	allowed, err := h.auth.MailLoginAllowed(ctx, owner)
	if err != nil {
		return err
	}
	approved, err := h.auth.MailLoginApproved(ctx, login)
	if err != nil {
		return err
	}
	taken, err := h.auth.MailLoginAddressTaken(ctx, owner, login.Address)
	if err != nil {
		return err
	}
	switch {
	case !allowed:
		data.Refusal = accountMailSignInRefusal(ctx, auth.ErrSignInMethodNotAllowed)
	case !approved:
		data.Refusal = accountMailSignInRefusal(ctx, auth.ErrMailLoginNotApproved)
	case taken:
		data.Refusal = accountMailSignInRefusal(ctx, auth.ErrMailLoginAddressTaken)
	}
	return nil
}

// accountMailSignInRefusal tells someone why they can't sign in with an
// account, or go on doing so, or "" when err isn't about that.
func accountMailSignInRefusal(ctx context.Context, err error) string {
	var allowlist *storage.MailAllowlistError
	switch {
	case errors.Is(err, auth.ErrMailLoginRejected):
		return i18n.T(ctx, "settings.account.mail_sign_in.refused_password")
	case errors.As(err, &allowlist):
		return serverText(ctx, allowlist.Error())
	case errors.Is(err, auth.ErrMailLoginServerUnavailable):
		return i18n.T(ctx, "admin.user.mail_sign_in.no_answer")
	case errors.Is(err, auth.ErrMailLoginStale):
		return i18n.T(ctx, "admin.user.mail_sign_in.stale")
	case errors.Is(err, auth.ErrMailLoginAddressTaken):
		return i18n.T(ctx, "settings.account.mail_sign_in.taken")
	case errors.Is(err, auth.ErrMailLoginNotApproved):
		return i18n.T(ctx, "settings.account.mail_sign_in.not_approved")
	case errors.Is(err, auth.ErrSignInMethodNotAllowed):
		return i18n.T(ctx, "settings.account.mail_sign_in.policy")
	case errors.Is(err, auth.ErrMailLoginAccountUnsuitable), errors.Is(err, auth.ErrMailLoginAccountChanged):
		return i18n.T(ctx, "admin.user.mail_sign_in.unsuitable")
	case errors.Is(err, auth.ErrMailLoginOff):
		return i18n.T(ctx, "settings.account.mail_sign_in.already_off")
	case errors.Is(err, auth.ErrLastAuthenticator):
		return i18n.T(ctx, "settings.account.mail_sign_in.off_only_way")
	}
	return ""
}

// handleChangeAccountMailSignIn turns signing in with the account on or off.
// Refused, the dialog's form comes back with why, as the account is now.
func (h *Handler) handleChangeAccountMailSignIn(off bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.auth == nil || !h.auth.HasMailLogin() {
			http.NotFound(w, r)
			return
		}
		ctx, accountID := r.Context(), r.PathValue("id")
		var err error
		state := "on"
		if off {
			state = "off"
			err = h.auth.TurnOffOwnMailLogin(ctx, auth.GetSessionToken(r), accountID)
		} else {
			_, err = h.auth.TurnOnOwnMailLogin(ctx, auth.GetSessionToken(r), accountID, r.PostFormValue("reference"))
		}
		if err == nil {
			w.Header().Set("HX-Trigger", `{"`+accountMailSignInChanged+`":"`+state+`"}`)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		failure := accountMailSignInRefusal(ctx, err)
		switch {
		case errors.Is(err, auth.ErrRecentStepUpRequired):
			// The dialog asks them to verify it's them.
		case failure == "":
			log.Printf("change signing in with account %s: %v", accountID, err)
			failure = i18n.T(ctx, "admin.user.mail_sign_in.failed")
		case errors.Is(err, auth.ErrMailLoginServerUnavailable):
			log.Printf("check the saved password of account %s for signing in: %v", accountID, err)
		}
		data, ok := h.accountMailSignInData(w, r, off)
		if !ok {
			return
		}
		if data.Refusal == "" && !data.OnlyWay {
			data.Error = failure
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.AccountMailSignInForm(data).Render(ctx, w); err != nil {
			log.Printf("render the form for signing in with a mail account: %v", err)
		}
	}
}
