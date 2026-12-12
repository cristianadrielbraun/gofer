package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func (h *Handler) registerAdminServiceAccountRoutes(adminRoute adminRouteFunc) {
	base := views.AdminServiceAccountsPath
	account := base + "/{accountID}/"
	revoke := account + views.AdminServiceAccountDialogRevoke + "/{tokenID}"
	adminRoute("GET "+base, authz.AdminsRead, h.handleAdminServiceAccounts)
	adminRoute("GET "+base+"/{$}", authz.AdminsRead, h.handleAdminServiceAccounts)
	adminRoute("GET "+base+"/new", authz.AdminsManage, func(w http.ResponseWriter, r *http.Request) {
		h.renderAdminServiceAccounts(w, r, adminServiceAccountsExtras{createOpen: true})
	})
	adminRoute("POST "+base, authz.AdminsManage, h.handleCreateAdminServiceAccount)
	adminRoute("GET "+base+"/{accountID}", authz.AdminsRead, h.handleAdminServiceAccountPage(""))
	for _, dialog := range []string{
		views.AdminServiceAccountDialogToken, views.AdminServiceAccountDialogRole,
		views.AdminServiceAccountDialogDisable, views.AdminServiceAccountDialogDelete,
	} {
		adminRoute("GET "+account+dialog, authz.AdminsManage, h.handleAdminServiceAccountPage(dialog))
	}
	adminRoute("GET "+revoke, authz.AdminsManage, h.handleAdminServiceAccountPage(views.AdminServiceAccountDialogRevoke))
	adminRoute("POST "+account+views.AdminServiceAccountDialogToken, authz.AdminsManage, h.handleCreateAdminAPIToken)
	adminRoute("POST "+revoke, authz.AdminsManage, h.handleRevokeAdminAPIToken)
	adminRoute("POST "+account+views.AdminServiceAccountDialogRole, authz.AdminsManage, h.handleSetAdminServiceAccountRole)
	adminRoute("POST "+account+views.AdminServiceAccountDialogDisable, authz.AdminsManage, h.handleSetAdminServiceAccountDisabled(true))
	adminRoute("POST "+account+views.AdminServiceAccountDialogEnable, authz.AdminsManage, h.handleSetAdminServiceAccountDisabled(false))
	adminRoute("POST "+account+views.AdminServiceAccountDialogDelete, authz.AdminsManage, h.handleDeleteAdminServiceAccount)
}

// adminServiceAccountAddress reports whether path is the Service accounts
// page, a service account's page, or a dialog on it, which verification
// may lead back to.
func adminServiceAccountAddress(path string) bool {
	if path == views.AdminServiceAccountsPath || path == views.AdminServiceAccountsPath+"/new" {
		return true
	}
	rest, ok := strings.CutPrefix(path, views.AdminServiceAccountsPath+"/")
	if !ok {
		return false
	}
	id, dialog, _ := strings.Cut(rest, "/")
	if id == "" || strings.ContainsAny(id, "?#%") {
		return false
	}
	switch dialog {
	case "", views.AdminServiceAccountDialogToken, views.AdminServiceAccountDialogRole,
		views.AdminServiceAccountDialogDisable, views.AdminServiceAccountDialogDelete:
		return true
	}
	token, ok := strings.CutPrefix(dialog, views.AdminServiceAccountDialogRevoke+"/")
	return ok && token != "" && !strings.ContainsAny(token, "/?#%")
}

// adminServiceAccountsExtras are what the Service accounts page shows over
// its list: the New service account dialog as it was sent, and a change
// that was refused.
type adminServiceAccountsExtras struct {
	status     int
	form       views.AdminServiceAccountForm
	createOpen bool
	pageError  string
}

func (h *Handler) handleAdminServiceAccounts(w http.ResponseWriter, r *http.Request) {
	h.renderAdminServiceAccounts(w, r, adminServiceAccountsExtras{})
}

func (h *Handler) renderAdminServiceAccounts(w http.ResponseWriter, r *http.Request, extras adminServiceAccountsExtras) {
	ctx := r.Context()
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	accounts, err := h.adminService().ServiceAccounts(ctx, actor)
	if admin.CodeOf(err) == admin.CodeForbidden {
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	}
	if err != nil {
		log.Printf("load service accounts: %v", err)
		http.Error(w, i18n.T(ctx, "admin.service_accounts.error.load"), http.StatusInternalServerError)
		return
	}
	_, groups, err := h.adminRolesAndGroups(ctx)
	if err != nil {
		log.Printf("load groups for service accounts: %v", err)
		http.Error(w, i18n.T(ctx, "admin.service_accounts.error.load"), http.StatusInternalServerError)
		return
	}
	form := extras.form
	if form.Role.Role == "" {
		form.Role.Role = string(authz.RoleAuditor)
	}
	adminNameRoleGroups(&form.Role, groups)
	data := views.AdminServiceAccountsData{
		Form: form, CreateOpen: extras.createOpen, Groups: groups,
		CSRFToken: auth.CSRFToken(ctx, http.MethodPost, views.AdminServiceAccountsPath),
	}
	for _, account := range accounts {
		data.Accounts = append(data.Accounts, adminServiceAccountRow(account))
	}
	returnTo := views.AdminServiceAccountsPath
	if extras.createOpen {
		returnTo += "/new"
	}
	verification, stepUp, ok := h.adminStepUpVerification(w, r, returnTo, extras.pageError != "")
	if !ok {
		return
	}
	data.Verifying = stepUp && verification.Open
	h.renderAdminPage(w, r, adminStatus(extras.status), views.AdminShellPage{
		Section:      views.AdminSectionServiceAccounts,
		Content:      views.AdminServiceAccountsPage(data, verification),
		Toasts:       adminErrorToasts(extras.pageError),
		DialogReturn: views.AdminServiceAccountsPath,
	})
}

func adminServiceAccountRow(account auth.ServiceAccount) views.AdminServiceAccountRow {
	row := views.AdminServiceAccountRow{
		ID: account.ID, Name: account.Name, Description: account.Description, Status: string(account.Status),
		Tokens: account.Tokens, LastUsedAt: account.LastUsedAt,
		Role: views.AdminRoleData{Role: string(account.Role.Role)},
	}
	for _, group := range account.Role.Groups {
		row.Role.Groups = append(row.Role.Groups, views.AdminGroupRef{ID: group.ID, Name: group.Name})
	}
	return row
}

// adminNameRoleGroups names the groups chosen in a role's fields, which
// come back from the form as IDs.
func adminNameRoleGroups(role *views.AdminRoleData, groups []views.AdminGroupRef) {
	for i, chosen := range role.Groups {
		for _, group := range groups {
			if group.ID == chosen.ID {
				role.Groups[i].Name = group.Name
			}
		}
	}
}

// adminRoleDataFromForm is the role and groups chosen in a role's fields,
// as the fields show them again.
func adminRoleDataFromForm(r *http.Request) (authz.Role, []string, views.AdminRoleData) {
	role, groupIDs := adminRoleFromForm(r)
	data := views.AdminRoleData{Role: string(role)}
	for _, id := range groupIDs {
		data.Groups = append(data.Groups, views.AdminGroupRef{ID: id})
	}
	return role, groupIDs, data
}

func (h *Handler) handleCreateAdminServiceAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	role, groupIDs, roleData := adminRoleDataFromForm(r)
	form := views.AdminServiceAccountForm{Name: r.PostFormValue("name"), Description: r.PostFormValue("description"), Role: roleData}
	account, err := h.adminService().CreateServiceAccount(ctx, actor, form.Name, form.Description, role, groupIDs)
	if err == nil {
		h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.service_accounts.created", "account", account.Name))
		redirectAdmin(w, r, views.AdminServiceAccountPath(account.ID))
		return
	}
	extras := adminServiceAccountsExtras{form: form, createOpen: true, status: http.StatusBadRequest}
	var validation *auth.ServiceAccountValidationError
	if errors.As(err, &validation) {
		extras.form.NameError = adminServiceAccountFieldError(ctx, validation.Fields["name"], 0)
		if validation.Fields["name"] == auth.FieldInvalid {
			extras.form.NameError = i18n.T(ctx, "admin.service_accounts.error.name_invalid")
		}
		extras.form.DescriptionError = adminServiceAccountFieldError(ctx, validation.Fields["description"], auth.MaxServiceAccountDescription)
	} else {
		extras.status, extras.pageError = adminServiceAccountRefusal(ctx, err, "creating")
		extras.createOpen = extras.status != http.StatusForbidden
	}
	h.renderAdminServiceAccounts(w, r, extras)
}

// adminServiceAccountFieldError says what's wrong with a field, from its
// auth.Field code, or "" when nothing is.
func adminServiceAccountFieldError(ctx context.Context, code string, limit int) string {
	switch code {
	case "":
		return ""
	case auth.FieldTaken:
		return i18n.T(ctx, "admin.service_accounts.error.name_taken")
	case auth.FieldTooLong:
		return i18n.N(ctx, "admin.service_accounts.error.too_long", limit, "count", i18n.Number(ctx, limit))
	case auth.FieldRequired:
		return i18n.T(ctx, "admin.service_accounts.error.required")
	}
	return i18n.T(ctx, "admin.service_accounts.error.invalid_text")
}

// adminServiceAccountRefusal is the status and message for a change to a
// service account that didn't go through for a reason no field shows.
func adminServiceAccountRefusal(ctx context.Context, err error, doing string) (int, string) {
	switch admin.CodeOf(err) {
	case admin.CodeForbidden:
		return http.StatusForbidden, i18n.T(ctx, "server.error.admin_access_required")
	case admin.CodeVerificationRequired:
		return http.StatusForbidden, i18n.T(ctx, "admin.service_accounts.error.verify")
	case admin.CodeUnavailable:
		return http.StatusConflict, i18n.T(ctx, "admin.service_accounts.error.unavailable")
	case admin.CodeInvalid:
		return http.StatusBadRequest, i18n.T(ctx, "admin.service_accounts.error.invalid")
	}
	log.Printf("%s a service account: %v", doing, err)
	return http.StatusInternalServerError, i18n.T(ctx, "admin.service_accounts.error.failed")
}

// adminServiceAccountExtras are what a service account's page shows over
// itself: a dialog as it was sent, a token just made, and a change that
// was refused.
type adminServiceAccountExtras struct {
	status    int
	dialog    string
	tokenForm *views.AdminServiceAccountTokenForm
	roleForm  *views.AdminRoleData
	created   *views.AdminServiceAccountCreatedToken
	pageError string
}

func (h *Handler) handleAdminServiceAccountPage(dialog string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		extras := adminServiceAccountExtras{dialog: dialog}
		if dialog == "" {
			if actor, ok := h.adminActor(w, r); ok {
				if created, ok := h.takeAdminReveal(w, r, actor.SessionID); ok {
					if reveal, ok := created.(adminCreatedTokenReveal); ok && reveal.accountID == r.PathValue("accountID") {
						extras.created = &reveal.token
					}
				}
			} else {
				return
			}
		}
		h.renderAdminServiceAccountPage(w, r, extras)
	}
}

func (h *Handler) renderAdminServiceAccountPage(w http.ResponseWriter, r *http.Request, extras adminServiceAccountExtras) {
	ctx := r.Context()
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	accountID := r.PathValue("accountID")
	account, tokens, err := h.adminService().ServiceAccount(ctx, actor, accountID)
	switch admin.CodeOf(err) {
	case "":
	case admin.CodeForbidden:
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	case admin.CodeUnavailable:
		if extras.pageError != "" {
			// The service account went while the change was on its way.
			h.setAdminFlashError(w, extras.pageError)
			redirectAdmin(w, r, views.AdminServiceAccountsPath)
			return
		}
		http.NotFound(w, r)
		return
	default:
		log.Printf("load service account %q: %v", accountID, err)
		http.Error(w, i18n.T(ctx, "admin.service_accounts.error.load"), http.StatusInternalServerError)
		return
	}
	_, groups, err := h.adminRolesAndGroups(ctx)
	if err != nil {
		log.Printf("load groups for service account %q: %v", accountID, err)
		http.Error(w, i18n.T(ctx, "admin.service_accounts.error.load"), http.StatusInternalServerError)
		return
	}
	row := adminServiceAccountRow(account)
	data := views.AdminServiceAccountPageData{
		Account: row, CreatedAt: account.CreatedAt, CreatedBy: account.CreatedBy, Groups: groups,
		Dialog: extras.dialog, Created: extras.created, RoleForm: row.Role,
		TokenForm: views.AdminServiceAccountTokenForm{Lifetime: views.AdminServiceAccountDefaultLifetime},
		CSRF: views.AdminServiceAccountCSRF{
			Token:   auth.CSRFToken(ctx, http.MethodPost, views.AdminServiceAccountPath(account.ID, views.AdminServiceAccountDialogToken)),
			Role:    auth.CSRFToken(ctx, http.MethodPost, views.AdminServiceAccountPath(account.ID, views.AdminServiceAccountDialogRole)),
			Disable: auth.CSRFToken(ctx, http.MethodPost, views.AdminServiceAccountPath(account.ID, views.AdminServiceAccountDialogDisable)),
			Enable:  auth.CSRFToken(ctx, http.MethodPost, views.AdminServiceAccountPath(account.ID, views.AdminServiceAccountDialogEnable)),
			Delete:  auth.CSRFToken(ctx, http.MethodPost, views.AdminServiceAccountPath(account.ID, views.AdminServiceAccountDialogDelete)),
		},
	}
	if extras.tokenForm != nil {
		data.TokenForm = *extras.tokenForm
	}
	if extras.roleForm != nil {
		data.RoleForm = *extras.roleForm
		adminNameRoleGroups(&data.RoleForm, groups)
	}
	now := time.Now()
	tokenID := r.PathValue("tokenID")
	for _, token := range tokens {
		shown := views.AdminServiceAccountToken{
			ID: token.ID, Name: token.Name, Hint: token.Hint, CreatedAt: token.CreatedAt, CreatedBy: token.CreatedBy,
			ExpiresAt: token.ExpiresAt, Expired: token.ExpiresAt != nil && !token.ExpiresAt.After(now),
			LastUsedAt: token.LastUsedAt, LastUsedClient: token.LastUsedClient, RevokedAt: token.RevokedAt,
		}
		data.Tokens = append(data.Tokens, shown)
		if token.ID == tokenID && token.RevokedAt == nil {
			data.Revoking = &shown
		}
	}
	returnTo := views.AdminServiceAccountPath(account.ID, extras.dialog)
	if extras.dialog == views.AdminServiceAccountDialogRevoke {
		if data.Revoking == nil {
			// A token revoked already, or someone else's: the page as it is.
			data.Dialog, returnTo = "", views.AdminServiceAccountPath(account.ID)
		} else {
			data.CSRF.Revoke = auth.CSRFToken(ctx, http.MethodPost, views.AdminServiceAccountPath(account.ID, views.AdminServiceAccountDialogRevoke, tokenID))
			returnTo = views.AdminServiceAccountPath(account.ID, views.AdminServiceAccountDialogRevoke, tokenID)
		}
	}
	verification, stepUp, ok := h.adminStepUpVerification(w, r, returnTo, extras.pageError != "")
	if !ok {
		return
	}
	data.Verifying = stepUp && verification.Open
	h.renderAdminPage(w, r, adminStatus(extras.status), views.AdminShellPage{
		Section:      views.AdminSectionServiceAccounts,
		Content:      views.AdminServiceAccountPage(data, verification),
		Toasts:       adminErrorToasts(extras.pageError),
		DialogReturn: views.AdminServiceAccountPath(account.ID),
	})
}

// adminCreatedTokenReveal is a new token waiting to be shown on its
// service account's page, and only there.
type adminCreatedTokenReveal struct {
	accountID string
	token     views.AdminServiceAccountCreatedToken
}

// adminAPITokenLifetime is how long a token lasts for a choice of the New
// token dialog, zero for never; ok is false for anything else.
func adminAPITokenLifetime(choice string) (time.Duration, bool) {
	switch choice {
	case "30":
		return 30 * 24 * time.Hour, true
	case "90":
		return 90 * 24 * time.Hour, true
	case "365":
		return 365 * 24 * time.Hour, true
	case "never":
		return 0, true
	}
	return 0, false
}

func (h *Handler) handleCreateAdminAPIToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	form := views.AdminServiceAccountTokenForm{Name: r.PostFormValue("name"), Lifetime: r.PostFormValue("lifetime")}
	extras := adminServiceAccountExtras{dialog: views.AdminServiceAccountDialogToken, tokenForm: &form, status: http.StatusBadRequest}
	lifetime, valid := adminAPITokenLifetime(form.Lifetime)
	if !valid {
		form.Lifetime = views.AdminServiceAccountDefaultLifetime
		extras.pageError = i18n.T(ctx, "admin.service_accounts.error.invalid")
		h.renderAdminServiceAccountPage(w, r, extras)
		return
	}
	token, err := h.adminService().CreateAPIToken(ctx, actor, r.PathValue("accountID"), form.Name, lifetime)
	if err == nil {
		// The token is shown once, on the account's page; a redirect keeps a
		// reload from making another one.
		h.setAdminReveal(w, actor.SessionID, adminCreatedTokenReveal{accountID: r.PathValue("accountID"), token: views.AdminServiceAccountCreatedToken{
			Name: token.Name, Token: token.Token, ExpiresAt: token.ExpiresAt,
		}})
		redirectAdmin(w, r, views.AdminServiceAccountPath(r.PathValue("accountID")))
		return
	}
	var validation *auth.ServiceAccountValidationError
	if errors.As(err, &validation) {
		form.NameError = adminServiceAccountFieldError(ctx, validation.Fields["name"], auth.MaxAPITokenName)
	} else {
		extras.status, extras.pageError = adminServiceAccountRefusal(ctx, err, "making a token for")
		if extras.status == http.StatusForbidden && admin.CodeOf(err) == admin.CodeForbidden {
			extras.dialog = ""
		}
	}
	h.renderAdminServiceAccountPage(w, r, extras)
}

func (h *Handler) handleRevokeAdminAPIToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	accountID := r.PathValue("accountID")
	if err := h.adminService().RevokeAPIToken(ctx, actor, accountID, r.PathValue("tokenID")); err != nil {
		status, message := adminServiceAccountRefusal(ctx, err, "revoking a token of")
		extras := adminServiceAccountExtras{status: status, pageError: message}
		if admin.CodeOf(err) == admin.CodeVerificationRequired {
			extras.dialog = views.AdminServiceAccountDialogRevoke
		}
		if errors.Is(err, auth.ErrAPITokenNotFound) {
			// The token went; the account is still there.
			h.setAdminFlashError(w, message)
			redirectAdmin(w, r, views.AdminServiceAccountPath(accountID))
			return
		}
		h.renderAdminServiceAccountPage(w, r, extras)
		return
	}
	h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.service_account.revoked_done"))
	redirectAdmin(w, r, views.AdminServiceAccountPath(accountID))
}

func (h *Handler) handleSetAdminServiceAccountRole(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	accountID := r.PathValue("accountID")
	role, groupIDs, roleData := adminRoleDataFromForm(r)
	// A service account is an administrator, so its role changes the same
	// way; auth refuses Super admin for it.
	if err := h.adminService().SetAdministratorRole(ctx, actor, accountID, role, groupIDs); err != nil {
		status, message := adminServiceAccountRefusal(ctx, err, "changing the role of")
		extras := adminServiceAccountExtras{status: status, pageError: message, roleForm: &roleData}
		if status != http.StatusForbidden || admin.CodeOf(err) == admin.CodeVerificationRequired {
			extras.dialog = views.AdminServiceAccountDialogRole
		}
		h.renderAdminServiceAccountPage(w, r, extras)
		return
	}
	h.setAdminFlashSuccess(w, i18n.T(ctx, "auth.admin.administrators.role_changed"))
	redirectAdmin(w, r, views.AdminServiceAccountPath(accountID))
}

func (h *Handler) handleSetAdminServiceAccountDisabled(disabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := h.adminActor(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		accountID := r.PathValue("accountID")
		if err := h.adminService().SetServiceAccountDisabled(ctx, actor, accountID, disabled); err != nil {
			status, message := adminServiceAccountRefusal(ctx, err, "changing the status of")
			extras := adminServiceAccountExtras{status: status, pageError: message}
			if disabled && admin.CodeOf(err) == admin.CodeVerificationRequired {
				extras.dialog = views.AdminServiceAccountDialogDisable
			}
			h.renderAdminServiceAccountPage(w, r, extras)
			return
		}
		message := "admin.service_account.enabled"
		if disabled {
			message = "admin.service_account.disabled"
		}
		h.setAdminFlashSuccess(w, i18n.T(ctx, message))
		redirectAdmin(w, r, views.AdminServiceAccountPath(accountID))
	}
}

func (h *Handler) handleDeleteAdminServiceAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	accountID := r.PathValue("accountID")
	name := ""
	if account, _, err := h.adminService().ServiceAccount(ctx, actor, accountID); err == nil {
		name = account.Name
	}
	if err := h.adminService().DeleteServiceAccount(ctx, actor, accountID); err != nil {
		status, message := adminServiceAccountRefusal(ctx, err, "deleting")
		extras := adminServiceAccountExtras{status: status, pageError: message}
		if admin.CodeOf(err) == admin.CodeVerificationRequired {
			extras.dialog = views.AdminServiceAccountDialogDelete
		}
		h.renderAdminServiceAccountPage(w, r, extras)
		return
	}
	h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.service_accounts.deleted", "account", name))
	redirectAdmin(w, r, views.AdminServiceAccountsPath)
}
