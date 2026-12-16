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
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// adminAdministratorsExtras are what the Administrators page shows over its
// list: the invitation form as it was sent, a new invitation or sign-in
// reset, a change's dialog, or a change that was refused.
type adminAdministratorsExtras struct {
	status          int
	form            views.AdminUserInvitationFormData
	result          *views.AdminUserInvitationData
	credentialReset *views.AdminUserCredentialResetData
	dialog          *views.AdminUserDialog
	pageError       string
	// returnTo is where verification leads back to; the page when empty.
	returnTo string
}

func (h *Handler) handleAdminAdministrators(w http.ResponseWriter, r *http.Request) {
	result, _ := h.takeAdminResult(w, r)
	h.renderAdminAdministrators(w, r, adminAdministratorsExtras{result: result.invitation, credentialReset: result.reset})
}

// renderAdminAdministrators draws the Administrators page: every
// administrator, pending ones included, with how they sign in.
func (h *Handler) renderAdminAdministrators(w http.ResponseWriter, r *http.Request, extras adminAdministratorsExtras) {
	ctx := r.Context()
	if h.auth == nil || !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	user, session := auth.GetCurrentUser(ctx), auth.GetCurrentSession(ctx)
	if user == nil || session == nil {
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	}
	page, err := h.auth.ListAdministratorUserPage(ctx, user.ID, session.ID, auth.AdministratorUserQuery{
		Administrators: true, Sort: auth.AdministratorUserSortStatus, Limit: auth.MaxAdministratorUserPageSize,
	})
	if errors.Is(err, auth.ErrAdministratorRequired) {
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	}
	if err != nil {
		log.Printf("load administrators: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_load_administrator_users"), http.StatusInternalServerError)
		return
	}
	policy, err := h.auth.InstanceSecurityPolicy(ctx)
	if err != nil {
		log.Printf("load administrators' MFA policy: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_load_administrator_users"), http.StatusInternalServerError)
		return
	}
	rows := adminUsersViewData(page.Users, user.ID, policy.MFA).Users
	roles, groups, err := h.adminRolesAndGroups(ctx)
	if err != nil {
		log.Printf("load administrator roles: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_load_administrator_users"), http.StatusInternalServerError)
		return
	}
	data := views.AdminAdministratorsData{Dialog: extras.dialog, Result: extras.result, CredentialReset: extras.credentialReset}
	for i, person := range page.Users {
		row := rows[i]
		row.ListPath = views.AdminAdministratorsPath
		administrator := views.AdminAdministratorData{User: row, HasSecondFactor: person.HasSecondFactor, Role: roles[person.ID]}
		if person.Status != auth.UserStatusPending {
			detail, err := h.auth.GetAdministratorUser(ctx, user.ID, session.ID, person.ID)
			if err != nil {
				log.Printf("load administrator %q: %v", person.ID, err)
				http.Error(w, i18n.T(ctx, "server.error.failed_to_load_administrator_users"), http.StatusInternalServerError)
				return
			}
			administrator.Passkeys, administrator.RecoveryCodesLeft, administrator.WorkingSessions = detail.Passkeys, detail.RecoveryCodesLeft, detail.WorkingSessions
		}
		data.Administrators = append(data.Administrators, administrator)
	}
	if data.Dialog != nil {
		data.Dialog.User.ListPath = views.AdminAdministratorsPath
	}

	verification := views.AdminSecurityVerificationData{}
	access, err := h.auth.GetSecuritySettingsAccess(ctx, auth.GetSessionToken(r))
	switch {
	case err == nil:
		returnTo := extras.returnTo
		if returnTo == "" {
			returnTo = views.AdminAdministratorsPath
		}
		if data.StepUpRequired = !access.StepUpFresh; data.StepUpRequired {
			open := extras.pageError != "" || r.URL.Query().Get("verification_required") == "1"
			verification = adminSecurityVerificationViewData(ctx, access, returnTo, open)
		}
	case errors.Is(err, auth.ErrSecuritySessionInvalid):
		auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
		redirectAdmin(w, r, "/admin/login")
		return
	default:
		log.Printf("load administrator verification state: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_verify_administrator_session"), http.StatusInternalServerError)
		return
	}
	form := extras.form
	form.Administrator = true
	form.AllGroups = groups
	if form.AdminRole.Role == "" {
		form.AdminRole.Role = string(authz.RoleSuperAdmin)
	}
	// The groups sent back are IDs; the field shows them by name.
	for i, chosen := range form.AdminRole.Groups {
		for _, group := range groups {
			if group.ID == chosen.ID {
				form.AdminRole.Groups[i].Name = group.Name
			}
		}
	}
	data.Invitation = views.AdminUsersData{
		InvitationForm: form, StepUpRequired: data.StepUpRequired,
		InvitationCSRFToken: auth.CSRFToken(ctx, http.MethodPost, adminUserInvitationPath),
	}
	status := extras.status
	if status == 0 {
		status = http.StatusOK
	}
	h.renderAdminPage(w, r, status, views.AdminShellPage{
		Section:      views.AdminSectionAdministrators,
		Content:      views.AdminAdministratorsPage(data, verification),
		Toasts:       adminErrorToasts(extras.pageError),
		DialogReturn: views.AdminAdministratorsPath,
	})
}

// adminRoleFromForm is the role and groups chosen in a role's fields. The
// groups field sends one value per group, and a value can also list
// several, separated by commas. A role that covers everyone takes no
// groups, even when the form still has some.
func adminRoleFromForm(r *http.Request) (authz.Role, []string) {
	role := authz.Role(strings.TrimSpace(r.PostFormValue("admin_role")))
	if !authz.RoleScopable(role) {
		return role, nil
	}
	var groupIDs []string
	for _, value := range r.PostForm["role_groups"] {
		for _, id := range strings.Split(value, ",") {
			if id = strings.TrimSpace(id); id != "" {
				groupIDs = append(groupIDs, id)
			}
		}
	}
	return role, groupIDs
}

// adminRolesAndGroups are every administrator's role, by user ID, and
// every group a role could be limited to.
func (h *Handler) adminRolesAndGroups(ctx context.Context) (map[string]views.AdminRoleData, []views.AdminGroupRef, error) {
	actor, ok := admin.ActorFromContext(ctx)
	if !ok {
		return nil, nil, authz.ErrForbidden
	}
	assigned, err := h.auth.AdministratorRoles(ctx, actor.UserID)
	if err != nil {
		return nil, nil, err
	}
	roles := make(map[string]views.AdminRoleData, len(assigned))
	for id, role := range assigned {
		data := views.AdminRoleData{Role: string(role.Role)}
		for _, group := range role.Groups {
			data.Groups = append(data.Groups, views.AdminGroupRef{ID: group.ID, Name: group.Name})
		}
		roles[id] = data
	}
	list, err := h.auth.ListGroups(ctx, actor.UserID)
	if err != nil {
		return nil, nil, err
	}
	groups := make([]views.AdminGroupRef, len(list))
	for i, group := range list {
		groups[i] = views.AdminGroupRef{ID: group.ID, Name: group.Name}
	}
	return roles, groups, nil
}

// handleSetAdministratorRole changes another administrator's role, from
// the Change role dialog, and goes back to the Administrators page.
func (h *Handler) handleSetAdministratorRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderAdminAdministrators(w, r, adminAdministratorsExtras{status: http.StatusBadRequest, pageError: i18n.T(ctx, "auth.admin.administrators.role_invalid")})
		return
	}
	role, groupIDs := adminRoleFromForm(r)
	err := h.adminService().SetAdministratorRole(ctx, actor, r.PathValue("userID"), role, groupIDs)
	if err == nil {
		h.setAdminFlashSuccess(w, i18n.T(ctx, "auth.admin.administrators.role_changed"))
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, views.AdminAdministratorsPath, http.StatusSeeOther)
		return
	}
	extras := adminAdministratorsExtras{status: http.StatusBadRequest}
	switch code := admin.CodeOf(err); {
	case code == admin.CodeForbidden:
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	case code == admin.CodeVerificationRequired:
		extras.status, extras.pageError = http.StatusForbidden, i18n.T(ctx, "auth.admin.verify.administrator_role")
		extras.returnTo = adminUserRolePath(r.PathValue("userID"))
	case code == admin.CodeLastAdministrator:
		extras.status, extras.pageError = http.StatusConflict, i18n.T(ctx, "auth.admin.administrators.last_super")
	case code == admin.CodeInvalid:
		extras.pageError = i18n.T(ctx, "auth.admin.administrators.role_invalid")
	case code == admin.CodeUnavailable:
		extras.pageError = i18n.T(ctx, "auth.admin.users.user_unavailable")
	default:
		log.Printf("change administrator role: %v", err)
		extras.status, extras.pageError = http.StatusInternalServerError, i18n.T(ctx, "auth.admin.administrators.role_failed")
	}
	h.renderAdminAdministrators(w, r, extras)
}
