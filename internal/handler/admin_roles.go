package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// handleAdminRoles draws the Roles page: each role, what it may do, and
// the administrators who have it, pending and disabled ones included.
func (h *Handler) handleAdminRoles(w http.ResponseWriter, r *http.Request) {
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
		log.Printf("load administrators for roles: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_load_administrator_users"), http.StatusInternalServerError)
		return
	}
	policy, err := h.auth.InstanceSecurityPolicy(ctx)
	if err != nil {
		log.Printf("load administrators' MFA policy for roles: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_load_administrator_users"), http.StatusInternalServerError)
		return
	}
	roles, _, err := h.adminRolesAndGroups(ctx)
	if err != nil {
		log.Printf("load administrator roles: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_load_administrator_users"), http.StatusInternalServerError)
		return
	}
	byRole := map[string][]views.AdminAdministratorData{}
	for _, row := range adminUsersViewData(page.Users, user.ID, policy.MFA).Users {
		role := roles[row.ID]
		byRole[role.Role] = append(byRole[role.Role], views.AdminAdministratorData{User: row, Role: role})
	}
	var data views.AdminRolesData
	for _, role := range authz.Roles() {
		data.Roles = append(data.Roles, views.AdminRoleSummary{Role: string(role), Administrators: byRole[string(role)]})
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionRoles,
		Content: views.AdminRolesPage(data),
	})
}
