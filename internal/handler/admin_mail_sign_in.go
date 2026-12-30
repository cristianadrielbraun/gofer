package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	mailtransport "github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// An administrator lets someone sign in with one of their mail accounts
// from the person's page: a dialog at an address of its own shows where the
// password will go, and is where the change is sent.

func (h *Handler) registerAdminMailSignInRoutes(adminRoute adminRouteFunc) {
	// Turning it on takes the permission to change mail security too, unless
	// the account is on the server approved for its address: auth checks it.
	on := "/admin/users/{userID}/" + views.AdminUserMailSignIn("{accountID}")
	adminRoute("GET "+on, authz.UsersCredentials, h.handleAdminMailSignInDialog(false))
	adminRoute("POST "+on, authz.UsersCredentials, h.handleTurnMailSignInOn)
	off := "/admin/users/{userID}/" + views.AdminUserMailSignInOff
	adminRoute("GET "+off, authz.UsersCredentials, h.handleAdminMailSignInDialog(true))
	adminRoute("POST "+off, authz.UsersCredentials, h.handleTurnMailSignInOff)
}

// adminMailSignInAddress reports whether tab, the part of an address after
// the person, is one of the dialogs'.
func adminMailSignInAddress(tab string) bool {
	if tab == views.AdminUserMailSignInOff {
		return true
	}
	parts := strings.Split(tab, "/")
	return len(parts) == 3 && adminUserActionTargetID(parts[1]) && tab == views.AdminUserMailSignIn(parts[1])
}

// adminMailSignInServer is where a login account's password goes, as the
// Mailboxes tab words it, and whether the connection there is unencrypted.
func adminMailSignInServer(ctx context.Context, login auth.MailLogin) (server string, unencrypted bool) {
	if login.Provider == providers.ProviderJMAP {
		return login.JMAPSessionURL, strings.HasPrefix(strings.ToLower(login.JMAPSessionURL), "http://")
	}
	return adminUserMailServer(ctx, login.IMAPHost, login.IMAPPort, login.IMAPTLSMode), login.IMAPTLSMode == mailtransport.TLSModePlaintext
}

// adminMailSignInState compares someone's login account with the mail
// accounts they have, and returns the login as it is there. Unlike
// auth.MailLoginWorks, it can for someone disabled too.
func (h *Handler) adminMailSignInState(ctx context.Context, login auth.MailLogin, stored []storage.AdminMailbox) (views.AdminUserMailSignInState, auth.MailLogin, error) {
	for _, mailbox := range stored {
		if mailbox.ID != login.AccountID {
			continue
		}
		current, err := adminMailboxLogin(login, mailbox)
		if err == nil {
			err = h.auth.CheckMailLoginKept(ctx, login, current)
		}
		if errors.Is(err, auth.ErrMailLoginAccountChanged) {
			return views.AdminUserMailSignInChanged, login, nil
		}
		return views.AdminUserMailSignInWorks, current, err
	}
	return views.AdminUserMailSignInGone, login, nil
}

// adminMailboxLogin is login with the server and username mailbox has
// (currentMailLogin).
func adminMailboxLogin(login auth.MailLogin, mailbox storage.AdminMailbox) (auth.MailLogin, error) {
	cfg := &models.AccountConfig{Provider: mailbox.Provider, Username: mailbox.Username, AuthMethod: mailbox.AuthMethod,
		IMAPHost: mailbox.IMAPHost, IMAPPort: mailbox.IMAPPort, IMAPTLSMode: mailbox.IMAPTLSMode, JMAPSessionURL: mailbox.JMAPSessionURL}
	if mode, err := mailtransport.RequireTLSModeWithPlaintext("IMAP", mailbox.IMAPTLSMode, true); err == nil {
		cfg.IMAPTLSMode = mode
	}
	return currentMailLogin(login, cfg)
}

// loadAdminUserMailSignIn puts someone's login account in data, and marks
// it among their mailboxes, with those on the server approved for their
// address.
func (h *Handler) loadAdminUserMailSignIn(ctx context.Context, actor *auth.User, detail *auth.AdministratorUserDetail, data *views.AdminUserPageData) error {
	data.MailSignInOffered = h.auth.HasMailLogin()
	if !data.MailSignInOffered || detail.DeletionPending || detail.MailLogin == nil && len(data.Mailboxes) == 0 {
		return nil
	}
	stored, err := h.adminPersonMailboxes(ctx, actor, detail.ID)
	if err != nil {
		return err
	}
	for i := range data.Mailboxes {
		for _, mailbox := range stored {
			if mailbox.ID != data.Mailboxes[i].ID {
				continue
			}
			login, err := adminMailboxLogin(auth.MailLogin{UserID: detail.ID, AccountID: mailbox.ID, Address: strings.TrimSpace(mailbox.Email)}, mailbox)
			if err != nil {
				// It can't sign anyone in.
				continue
			}
			if data.Mailboxes[i].SignInApproved, err = h.auth.MailLoginApproved(ctx, login); err != nil {
				return err
			}
		}
	}
	login := detail.MailLogin
	if login == nil {
		return nil
	}
	state, current, err := h.adminMailSignInState(ctx, login.MailLogin, stored)
	if err != nil {
		return err
	}
	server, _ := adminMailSignInServer(ctx, current)
	data.MailSignIn = &views.AdminUserMailSignInData{Address: login.Address, Server: server, State: state, LastUsedAt: login.LastUsedAt}
	for i := range data.Mailboxes {
		if data.Mailboxes[i].ID == login.AccountID {
			data.Mailboxes[i].SignIn = data.MailSignIn.State
		}
	}
	return nil
}

// handleAdminMailSignInDialog answers a dialog's address: htmx gets the
// dialog alone, any other request the person's page with it open.
func (h *Handler) handleAdminMailSignInDialog(off bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, accountID := r.PathValue("userID"), r.PathValue("accountID")
		tab, list := adminMailSignInFrom(userID, r.URL.Query().Get("list"))
		dialog, ok := h.adminMailSignInDialog(w, r, userID, accountID, off, tab, list)
		if !ok {
			return
		}
		if r.Header.Get("HX-Request") != "true" {
			h.renderAdminUserPage(w, r, userID, tab, list, adminUserPageExtras{mailSignIn: dialog, returnTo: dialog.Path()})
			return
		}
		verification, _, ok := h.adminStepUpVerification(w, r, dialog.Path(), false)
		if !ok {
			return
		}
		if r.Header.Get(views.AdminVerificationOnPageHeader) != "" {
			verification = views.AdminSecurityVerificationData{}
		}
		h.writeAdminFragment(w, r, views.AdminMailSignInDialog(*dialog, verification))
	}
}

// adminMailSignInFrom is the tab of userID's page a change was made from,
// their Mailboxes tab when value doesn't say, and the Users list behind it.
func adminMailSignInFrom(userID, value string) (tab, list string) {
	if from, tab, list, ok := adminUserPageFrom(value); ok && from == userID && !adminMailSignInAddress(tab) {
		return tab, list
	}
	return views.AdminUserTabMailboxes, ""
}

// adminMailSignInDialog is the dialog for turning someone's mail account on
// to sign in with, or their login account off. ok is false when there's
// nothing to show and the request was answered.
func (h *Handler) adminMailSignInDialog(w http.ResponseWriter, r *http.Request, userID, accountID string, off bool, tab, list string) (dialog *views.AdminMailSignInDialogData, ok bool) {
	ctx := r.Context()
	actor, ok := h.adminActor(w, r)
	if !ok {
		return nil, false
	}
	detail, err := h.auth.GetAdministratorUser(ctx, actor.UserID, actor.SessionID, userID)
	if errors.Is(err, auth.ErrAdministratorUserNotFound) {
		h.setAdminFlashError(w, i18n.T(ctx, "admin.user.gone"))
		redirectAdmin(w, r, adminUsersPageBack(list))
		return nil, false
	}
	if err != nil {
		h.adminMailSignInUnreadable(w, r, userID, err)
		return nil, false
	}
	dialog = &views.AdminMailSignInDialogData{Off: off, UserID: detail.ID, Username: detail.Username, AccountID: accountID, Tab: tab, List: list}
	dialog.CSRFToken = auth.CSRFToken(ctx, http.MethodPost, dialog.Path())
	if off {
		if detail.MailLogin == nil {
			h.setAdminFlashError(w, i18n.T(ctx, "admin.user.mail_sign_in.already_off"))
			redirectAdmin(w, r, views.AdminUserPagePath(userID, tab, list))
			return nil, false
		}
		dialog.Address = detail.MailLogin.Address
		spare, err := h.auth.CanSpareMailLogin(ctx, detail.ID)
		if err != nil {
			h.adminMailSignInUnreadable(w, r, userID, err)
			return nil, false
		}
		dialog.OnlyWay = !spare
		allowed, err := h.auth.MailLoginAllowed(ctx, detail.ID)
		if err != nil {
			h.adminMailSignInUnreadable(w, r, userID, err)
			return nil, false
		}
		approved, err := h.auth.MailLoginServerFor(ctx, detail.MailLogin.Address)
		if err != nil {
			h.adminMailSignInUnreadable(w, r, userID, err)
			return nil, false
		}
		dialog.CanTurnOnAgain = allowed && approved != nil
		return dialog, true
	}

	login, err := h.auth.MailLoginAccount(ctx, detail.ID, accountID)
	if err != nil {
		if dialog.Refusal = adminMailSignInRefusal(ctx, err); dialog.Refusal == "" {
			h.adminMailSignInUnreadable(w, r, userID, err)
			return nil, false
		}
		return dialog, true
	}
	dialog.Address, dialog.Reference = login.Address, login.Reference()
	dialog.Server, dialog.Unencrypted = adminMailSignInServer(ctx, login)
	dialog.NoTwoFactor = detail.AuthenticatorAppSince == nil && !detail.MFARequired
	if detail.MailLogin != nil && detail.MailLogin.AccountID != login.AccountID {
		dialog.Replaces = detail.MailLogin.Address
	}
	allowed, err := h.auth.MailLoginAllowed(ctx, detail.ID)
	if err != nil {
		h.adminMailSignInUnreadable(w, r, userID, err)
		return nil, false
	}
	taken, err := h.auth.MailLoginAddressTaken(ctx, detail.ID, login.Address)
	if err != nil {
		h.adminMailSignInUnreadable(w, r, userID, err)
		return nil, false
	}
	approved, err := h.auth.MailLoginServerFor(ctx, login.Address)
	if err != nil {
		h.adminMailSignInUnreadable(w, r, userID, err)
		return nil, false
	}
	switch {
	case approved == nil:
	case approved.Has(login):
		dialog.Approved = approved.Domain
	default:
		dialog.ApprovedServer = approved.Server()
	}
	switch {
	case dialog.Approved == "" && !views.AdminCan(ctx, authz.SecurityChange):
		dialog.Refusal = i18n.T(ctx, "admin.user.mail_sign_in.needs_security")
	case !allowed:
		dialog.Refusal, dialog.PolicyRefusal = adminMailSignInRefusal(ctx, auth.ErrSignInMethodNotAllowed), true
	case taken:
		dialog.Refusal = adminMailSignInRefusal(ctx, auth.ErrMailLoginAddressTaken)
	}
	return dialog, true
}

func (h *Handler) adminMailSignInUnreadable(w http.ResponseWriter, r *http.Request, userID string, err error) {
	log.Printf("load the mail account user %q signs in with: %v", userID, err)
	http.Error(w, i18n.T(r.Context(), "admin.user.mailboxes_failed"), http.StatusInternalServerError)
}

// adminMailSignInRefusal says why an account can't be turned on to sign in
// with, or "" when err isn't about that.
func adminMailSignInRefusal(ctx context.Context, err error) string {
	var allowlist *storage.MailAllowlistError
	switch {
	case errors.Is(err, auth.ErrMailLoginRejected):
		return i18n.T(ctx, "admin.user.mail_sign_in.refused_password")
	case errors.As(err, &allowlist):
		return adminUserAllowlistRefusal(ctx, allowlist)
	case errors.Is(err, auth.ErrMailLoginServerUnavailable):
		return i18n.T(ctx, "admin.user.mail_sign_in.no_answer")
	case errors.Is(err, auth.ErrMailLoginStale):
		return i18n.T(ctx, "admin.user.mail_sign_in.stale")
	case errors.Is(err, auth.ErrMailLoginAddressTaken):
		return i18n.T(ctx, "admin.user.mail_sign_in.taken")
	case errors.Is(err, auth.ErrSignInMethodNotAllowed):
		return i18n.T(ctx, "admin.user.mail_sign_in.policy")
	case errors.Is(err, auth.ErrMailLoginAccountUnsuitable), errors.Is(err, auth.ErrMailLoginAccountChanged):
		return i18n.T(ctx, "admin.user.mail_sign_in.unsuitable")
	case errors.Is(err, auth.ErrMailLoginOff):
		return i18n.T(ctx, "admin.user.mail_sign_in.already_off")
	case errors.Is(err, auth.ErrMailLoginTargetInvalid):
		return i18n.T(ctx, "auth.admin.users.user_unavailable")
	}
	return ""
}

func (h *Handler) handleTurnMailSignInOn(w http.ResponseWriter, r *http.Request) {
	h.changeMailSignIn(w, r, false)
}

func (h *Handler) handleTurnMailSignInOff(w http.ResponseWriter, r *http.Request) {
	h.changeMailSignIn(w, r, true)
}

// changeMailSignIn turns signing in with a mail account on or off, and goes
// back to the tab it was changed from. A change that was refused but can be
// tried again shows its dialog again, as the account is now.
func (h *Handler) changeMailSignIn(w http.ResponseWriter, r *http.Request, off bool) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	userID, accountID := r.PathValue("userID"), r.PathValue("accountID")
	tab, list := adminMailSignInFrom(userID, r.PostFormValue("list"))
	var change *auth.MailLoginChange
	var err error
	if off {
		change, err = h.adminService().TurnMailSignInOff(ctx, actor, userID)
	} else {
		change, err = h.adminService().TurnMailSignInOn(ctx, actor, userID, accountID, r.PostFormValue("reference"))
	}
	if err == nil {
		key := "admin.user.mail_sign_in.turned_on"
		if off {
			key = "admin.user.mail_sign_in.turned_off"
		}
		h.setAdminFlashSuccess(w, i18n.T(ctx, key, "address", change.Address))
		redirectAdmin(w, r, views.AdminUserPagePath(userID, tab, list))
		return
	}

	extras := adminUserPageExtras{status: http.StatusConflict, pageError: adminMailSignInRefusal(ctx, err)}
	switch code := admin.CodeOf(err); {
	case code == admin.CodeForbidden:
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	case code == admin.CodeVerificationRequired:
		extras.status, extras.pageError, extras.verify = http.StatusForbidden, i18n.T(ctx, "auth.admin.verify.mail_sign_in"), true
	case extras.pageError == "":
		log.Printf("change the mail account user %q signs in with: %v", userID, err)
		extras.status, extras.pageError = http.StatusInternalServerError, i18n.T(ctx, "admin.user.mail_sign_in.failed")
	case errors.Is(err, auth.ErrMailLoginServerUnavailable):
		log.Printf("check the saved password of user %q's mail account %s: %v", userID, accountID, err)
	}
	if extras.verify || errors.Is(err, auth.ErrMailLoginStale) || errors.Is(err, auth.ErrMailLoginServerUnavailable) || errors.Is(err, auth.ErrMailLoginRejected) {
		dialog, ok := h.adminMailSignInDialog(w, r, userID, accountID, off, tab, list)
		if !ok {
			return
		}
		extras.mailSignIn, extras.returnTo = dialog, dialog.Path()
	}
	h.renderAdminUserPage(w, r, userID, tab, list, extras)
}
