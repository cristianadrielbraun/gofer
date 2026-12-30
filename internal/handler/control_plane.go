package handler

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// RegisterAuthenticationRoutes mounts installation-wide assets and application
// authentication on the central handler. Mailbox OAuth callbacks and private
// security settings belong to the mailbox router. Administration is registered
// separately because its diagnostics and lifecycle actions depend on storage mode.
func (h *Handler) RegisterAuthenticationRoutes(mux *http.ServeMux) {
	setupAssetsRoutes(mux)

	mux.HandleFunc("GET /login", h.handleLogin)
	mux.HandleFunc("POST /login", h.handleLoginSubmit)
	mux.HandleFunc("POST /login/methods", h.handleLoginMethods)
	mux.HandleFunc("GET /admin/login", h.handleAdminLogin)
	mux.HandleFunc("POST /admin/login", h.handleAdminLoginSubmit)
	mux.HandleFunc("POST "+loginPasskeyStartPath, h.handleLoginPasskeyStart)
	mux.HandleFunc("POST "+loginPasskeyFinishPath, h.handleLoginPasskeyFinish)
	mux.HandleFunc("GET /login/mfa", h.handleLoginMFA)
	mux.HandleFunc("POST /login/mfa", h.handleLoginMFASubmit)
	mux.HandleFunc("GET /login/mfa/enroll", h.handleMFAEnrollment)
	mux.HandleFunc("POST /login/mfa/enroll", h.handleMFAEnrollmentSubmit)
	mux.HandleFunc("GET /login/mfa/enroll/codes", h.handleMFAEnrollmentCodes)
	mux.HandleFunc("POST /login/mfa/enroll/codes", h.handleMFAEnrollmentCodesSubmit)
	mux.HandleFunc("GET /login/mfa/recovery", h.handleRecoveryCodeLogin)
	mux.HandleFunc("POST /login/mfa/recovery", h.handleRecoveryCodeLoginSubmit)
	mux.HandleFunc("GET /login/recovery/mfa", h.handleRecoveryRepairMFA)
	mux.HandleFunc("POST /login/recovery/mfa", h.handleRecoveryRepairMFASubmit)
	mux.HandleFunc("GET /login/recovery/codes", h.handleRecoveryRepairCodes)
	mux.HandleFunc("POST /login/recovery/codes", h.handleRecoveryRepairCodesSubmit)
	mux.HandleFunc("GET /setup", h.handleSetup)
	mux.HandleFunc("POST /setup", h.handleSetupSubmit)
	mux.HandleFunc("GET /setup/owner", h.handleSetupOwner)
	mux.HandleFunc("POST /setup/owner", h.handleSetupOwnerSubmit)
	mux.HandleFunc("GET /setup/password", h.handleSetupPassword)
	mux.HandleFunc("POST /setup/password", h.handleSetupPasswordSubmit)
	mux.HandleFunc("GET /setup/mfa", h.handleSetupMFA)
	mux.HandleFunc("POST /setup/mfa", h.handleSetupMFASubmit)
	mux.HandleFunc("GET /setup/recovery", h.handleSetupRecovery)
	mux.HandleFunc("POST /setup/recovery", h.handleSetupRecoverySubmit)
	mux.HandleFunc("GET /setup/review", h.handleSetupReview)
	mux.HandleFunc("POST /setup/review", h.handleSetupReviewSubmit)
	mux.HandleFunc("GET /account/enroll", h.handleInvitationEnrollment)
	mux.HandleFunc("POST /account/enroll", h.handleInvitationEnrollmentSubmit)
	mux.HandleFunc("POST /account/enroll/google", h.handleInvitationGoogleEnrollment)
	mux.HandleFunc("GET /account/enroll/complete", h.handleInvitationEnrollmentComplete)
	mux.HandleFunc("GET "+auth.AdminEnrollmentPath, h.handleAdministratorEnrollment)
	mux.HandleFunc("POST "+auth.AdminEnrollmentPath, h.handleAdministratorEnrollmentSubmit)
	mux.HandleFunc("GET "+auth.AdminEnrollmentPath+"/complete", h.handleAdministratorEnrollmentComplete)
	mux.HandleFunc("GET "+auth.AdminResetPath, h.handleAdministratorReset)
	mux.HandleFunc("POST "+auth.AdminResetPath, h.handleAdministratorResetSubmit)
	mux.HandleFunc("GET "+auth.AdminResetPath+"/complete", h.handleAdministratorResetComplete)
	mux.HandleFunc("GET /account/redeem", h.handleCredentialRedemption)
	mux.HandleFunc("POST /account/redeem", h.handleCredentialRedemptionSubmit)
	mux.HandleFunc("POST "+credentialRedemptionPasskeyStartPath, h.handleCredentialRedemptionPasskeyStart)
	mux.HandleFunc("POST "+credentialRedemptionPasskeyFinishPath, h.handleCredentialRedemptionPasskeyFinish)
	for _, provider := range resetProviders {
		mux.HandleFunc("POST "+provider.path(), h.handleCredentialRedemptionProvider(provider))
	}
	mux.HandleFunc("GET /account/redeem/complete", h.handleCredentialRedemptionComplete)
	mux.HandleFunc("GET /account/recover", h.handlePasswordResetRequest)
	mux.HandleFunc("POST /account/recover", h.handlePasswordResetRequestSubmit)
	mux.HandleFunc("GET /auth/google", h.handleGoogleRedirect)
	mux.HandleFunc("GET /auth/google/login/callback", h.handleGoogleCallback)
	mux.HandleFunc("GET /auth/microsoft", h.handleMicrosoftRedirect)
	mux.HandleFunc("GET /auth/microsoft/login/callback", h.handleMicrosoftCallback)
	mux.HandleFunc("GET /auth/oidc", h.handleOIDCRedirect)
	mux.HandleFunc("GET /auth/oidc/callback", h.handleOIDCCallback)
	mux.HandleFunc("POST /auth/logout", h.handleLogout)
	mux.HandleFunc("GET "+auth.RequiredPasswordChangePath, h.handleRequiredPasswordChange)
	mux.HandleFunc("POST "+auth.RequiredPasswordChangePath, h.handleRequiredPasswordChangeSubmit)

}

func (h *Handler) registerAdministrationRoutes(mux *http.ServeMux) {
	mux.Handle("GET "+auth.ManagementAccountPath, h.managementAccountOnly(http.HandlerFunc(h.handleManagementAccountSecurity)))
	mux.Handle("GET /admin/account/security", h.managementAccountOnly(redirectAdminPage(auth.ManagementAccountPath)))
	h.registerAdminAPIRoutes(mux)
	h.registerConsoleRoutes(func(pattern string, permission authz.Permission, handler http.HandlerFunc) {
		mux.Handle(pattern, h.consoleMovedToSettings(h.adminOnly(withAuditClient(h.recordDeniedAttempts(h.requireAdminPermission(permission, handler))))))
	})
}

// adminRouteFunc adds a console route, open to administrators whose role
// includes permission.
type adminRouteFunc func(pattern string, permission authz.Permission, handler http.HandlerFunc)

// registerConsoleRoutes adds every console page and action, each with the
// permission it needs.
func (h *Handler) registerConsoleRoutes(adminRoute adminRouteFunc) {
	adminRoute("GET /admin", authz.OverviewRead, h.handleAdminRedirect)
	adminRoute("GET /admin/{$}", authz.OverviewRead, h.handleAdminRedirect)
	// System has only its diagnostics until its health page arrives.
	for _, path := range []string{views.AdminSystemPath, views.AdminDiagnosticsPath} {
		adminRoute("GET "+path, authz.DiagnosticsRead, redirectAdminPage(views.AdminAvatarsPath))
		adminRoute("GET "+path+"/{$}", authz.DiagnosticsRead, redirectAdminPage(views.AdminAvatarsPath))
	}
	adminRoute("GET "+strings.TrimSuffix(views.AdminAvatarsPath, "/"), authz.DiagnosticsRead, redirectAdminPage(views.AdminAvatarsPath))
	adminRoute("GET "+views.AdminAvatarsPath+"{$}", authz.DiagnosticsRead, h.handleAdmin)
	adminRoute("GET "+views.AdminAvatarsPath+"{tab}", authz.DiagnosticsRead, h.handleAdmin)
	adminRoute("GET "+views.AdminContactsPath, authz.DiagnosticsRead, h.handleAdminContacts)
	adminRoute("GET "+views.AdminContactsPath+"/{$}", authz.DiagnosticsRead, h.handleAdminContacts)
	adminRoute("GET "+views.AdminLabelsPath, authz.DiagnosticsRead, h.handleAdminLabels)
	adminRoute("GET "+views.AdminLabelsPath+"/{$}", authz.DiagnosticsRead, h.handleAdminLabels)
	adminRoute("GET "+views.AdminOperationsPath, authz.DiagnosticsRead, h.handleAdminOperations)
	adminRoute("GET "+views.AdminOperationsPath+"/{$}", authz.DiagnosticsRead, h.handleAdminOperations)
	adminRoute("GET "+views.AdminSearchPath, authz.OverviewRead, h.handleAdminSearch)
	h.registerOldAdminAddresses(adminRoute)
	adminRoute("GET /admin/users", authz.UsersRead, h.handleAdminUsers)
	adminRoute("GET "+views.AdminOverviewPath, authz.OverviewRead, h.handleAdminOverview)
	adminRoute("GET /admin/users/{$}", authz.UsersRead, h.handleAdminUsers)
	adminRoute("GET "+views.AdminUsersExportPath, authz.UsersExport, h.handleExportAdminUsers)
	adminRoute("GET "+views.AdminAdministratorsPath, authz.AdminsRead, h.handleAdminAdministrators)
	adminRoute("GET "+views.AdminAdministratorsPath+"/{$}", authz.AdminsRead, h.handleAdminAdministrators)
	adminRoute("GET "+views.AdminRolesPath, authz.AdminsRead, h.handleAdminRoles)
	adminRoute("GET "+views.AdminRolesPath+"/{$}", authz.AdminsRead, h.handleAdminRoles)
	adminRoute("GET /admin/users/{userID}", authz.UsersRead, h.handleAdminUserPage(views.AdminUserTabOverview))
	adminRoute("GET /admin/users/{userID}/"+views.AdminUserTabSignIn, authz.UsersRead, h.handleAdminUserPage(views.AdminUserTabSignIn))
	adminRoute("GET /admin/users/{userID}/"+views.AdminUserTabSessions, authz.UsersRead, h.handleAdminUserPage(views.AdminUserTabSessions))
	adminRoute("GET /admin/users/{userID}/"+views.AdminUserTabMailboxes, authz.UsersRead, h.handleAdminUserPage(views.AdminUserTabMailboxes))
	adminRoute("GET /admin/users/{userID}/"+views.AdminUserTabActivity, authz.UsersRead, h.handleAdminUserPage(views.AdminUserTabActivity))
	adminRoute("POST /admin/users/{userID}/sessions/{reference}/sign-out", authz.UsersAccess, h.handleSignOutAdminUserSession)
	h.registerAdminUserPolicyRoutes(adminRoute)
	h.registerAdminMailSignInRoutes(adminRoute)
	h.registerAdminMailServerRoutes(adminRoute)
	adminRoute("GET /admin/activity", authz.ActivityRead, h.handleAdminSecurityActivity)
	adminRoute("GET "+views.AdminAuditActivityPath, authz.ActivityRead, h.handleAdminAuditActivity)
	adminRoute("GET "+views.AdminAuditActivityPath+"/export", authz.ActivityExport, h.handleExportAdminAudit)
	adminRoute("POST "+views.AdminAuditActivityPath+"/retention", authz.ActivityRetention, h.handleSetAdminAuditRetention)
	adminRoute("POST "+views.AdminSecurityRetentionPath, authz.ActivityRetention, h.handleSetSecurityRetention)
	for _, route := range adminUserActionDialogRoutes {
		adminRoute("GET "+route.pattern, views.AdminUserActionPermission(route.action), h.handleAdminUserActionDialog(route.action))
	}
	adminRoute("POST /admin/users/invitations", authz.UsersInvite, h.handleCreateAdminUserInvitation)
	adminRoute("POST /admin/users/invitations/{reference}/revoke", authz.UsersInvite, h.handleRevokeAdminUserInvitation)
	adminRoute("POST /admin/users/invitations/{reference}/rotate", authz.UsersInvite, h.handleRotateAdminUserInvitation)
	adminRoute("POST /admin/users/{userID}/mfa-policy", authz.UsersMFAPolicy, h.handleSetAdminUserMFAPolicy)
	adminRoute("POST /admin/users/{userID}/status", authz.UsersAccess, h.handleSetAdminUserStatus)
	adminRoute("POST /admin/users/{userID}/credential-reset", authz.UsersCredentials, h.handleIssueAdminUserCredentialReset)
	adminRoute("POST /admin/users/{userID}/require-password-change", authz.UsersCredentials, h.handleRequireUserPasswordChange)
	adminRoute("POST /admin/users/{userID}/delete", authz.UsersDelete, h.handleDeleteAdminUser)
	adminRoute("POST /admin/users/{userID}/sign-out", authz.UsersAccess, h.handleSignOutAdminUser)
	adminRoute("POST /admin/users/{userID}/role", authz.AdminsManage, h.handleSetAdministratorRole)
	// Each change to many people has an address of its own: a pattern with
	// the change as a wildcard would overlap /admin/users/{userID}/….
	for _, action := range admin.BulkActions {
		adminRoute("GET "+adminUsersBulkPath(action), action.Permission(), h.handleAdminUsersBulkDialog(action))
		adminRoute("POST "+adminUsersBulkPath(action), action.Permission(), h.handleAdminUsersBulk(action))
	}
	// An administrator's own changes to many people that run in the
	// background; only they see and stop them here.
	adminRoute("GET "+views.AdminUsersBulkJobsPath, authz.UsersRead, h.handleAdminUsersBulkJobs)
	adminRoute("POST "+views.AdminUsersBulkJobsPath+"/{id}/stop", authz.UsersRead, h.handleStopAdminUsersBulkJob)
	adminRoute("GET /admin/security", authz.SecurityRead, h.handleAdminSecurity)
	adminRoute("GET "+views.AdminSecurityOverviewPath, authz.SecurityRead, h.handleAdminSecurityOverview)
	adminRoute("GET "+views.AdminSignInPath, authz.SecurityRead, h.handleAdminSignIn)
	adminRoute("GET "+views.AdminNetworkPath, authz.SecurityRead, h.handleAdminNetwork)
	adminRoute("GET "+views.AdminSystemHealthPath, authz.DiagnosticsRead, h.handleAdminSystemHealth)
	adminRoute("GET "+views.AdminConfigurationPath, authz.DiagnosticsRead, h.handleAdminConfiguration)
	adminRoute("GET "+views.AdminJobsPath, authz.DiagnosticsRead, h.handleAdminJobs)
	adminRoute("POST "+views.AdminJobsPath+"/{id}/stop", authz.DiagnosticsOperate, h.handleStopAdminJob)
	adminRoute("POST "+views.AdminSystemHealthUpdateCheckPath, authz.DiagnosticsRead, h.handleAdminSystemHealthUpdateCheck)
	adminRoute("POST /admin/security/proxies", authz.SecurityChange, h.handleSaveOutboundProxy)
	adminRoute("POST /admin/security/proxies/{id}/delete", authz.SecurityChange, h.handleDeleteOutboundProxy)
	h.registerAdminGroupRoutes(adminRoute)
	h.registerAdminServiceAccountRoutes(adminRoute)
	h.registerAdminPolicyRoutes(adminRoute)
	h.registerAdminPolicyPageRoutes(adminRoute)
	adminRoute("GET /api/admin/events", authz.DiagnosticsRead, h.handleSSE)
	adminRoute("GET /api/admin/mail-operations/status", authz.DiagnosticsRead, h.handleAdminMailOperationsStatus)
	adminRoute("GET /api/system/processing", authz.DiagnosticsRead, h.handleProcessingStatus)
	adminRoute("GET /api/admin/avatars/status", authz.DiagnosticsRead, h.handleAvatarStatus)
	adminRoute("GET /api/admin/contacts/status", authz.DiagnosticsRead, h.handleContactAdminStatus)
	adminRoute("GET /api/admin/labels/status", authz.DiagnosticsRead, h.handleLabelAdminStatus)
	adminRoute("GET /api/admin/avatars/attempts", authz.DiagnosticsRead, h.handleAvatarAttempts)
	adminRoute("GET /api/admin/avatars/senders", authz.DiagnosticsRead, h.handleAvatarSenders)
	adminRoute("GET /api/admin/avatars/{hash}", authz.DiagnosticsRead, h.handleAdminAvatarImage)
	adminRoute("GET /api/admin/avatars/contact-photo", authz.DiagnosticsRead, h.handleAdminContactPhoto)
	adminRoute("POST /api/admin/avatars/senders/{hash}/recheck", authz.DiagnosticsOperate, h.handleRecheckAvatarSender)
	adminRoute("POST /admin/avatar-backfill/recheck", authz.DiagnosticsOperate, h.handleForceAvatarBackfill)
	adminRoute("POST /admin/avatar-backfill/cancel", authz.DiagnosticsOperate, h.handleCancelAvatarBackfill)
	adminRoute("POST /admin/contacts/backfill", authz.DiagnosticsOperate, h.handleForceContactBackfill)
}

// RegisterAdministrationRoutes mounts the central control plane after owned
// mailbox registration. Lifecycle actions use that handler's deletion runtime;
// a partial router without the runtime refuses owned user deletion.
func (h *Handler) RegisterAdministrationRoutes(mux *http.ServeMux) {
	h.registerAdministrationRoutes(mux)
}

// registerOldAdminAddresses keeps the addresses the admin pages had before
// they moved, so bookmarks and links still arrive. Each sends its query
// along: the chosen webmail user, and notices after a security change.
func (h *Handler) registerOldAdminAddresses(adminRoute adminRouteFunc) {
	adminRoute("GET /admin/avatars", authz.DiagnosticsRead, redirectAdminPage(views.AdminAvatarsPath))
	adminRoute("GET /admin/avatars/{$}", authz.DiagnosticsRead, redirectAdminPage(views.AdminAvatarsPath))
	adminRoute("GET /admin/avatars/{tab}", authz.DiagnosticsRead, func(w http.ResponseWriter, r *http.Request) {
		redirectAdminPage(views.AdminAvatarsPath+url.PathEscape(r.PathValue("tab")))(w, r)
	})
	for old, page := range map[string]string{
		"/admin/contacts":   views.AdminContactsPath,
		"/admin/labels":     views.AdminLabelsPath,
		"/admin/operations": views.AdminOperationsPath,
	} {
		adminRoute("GET "+old, authz.DiagnosticsRead, redirectAdminPage(page))
		adminRoute("GET "+old+"/{$}", authz.DiagnosticsRead, redirectAdminPage(page))
	}
}

// redirectAdminPage sends a request on to target, keeping its query.
func redirectAdminPage(target string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		destination := target
		if r.URL.RawQuery != "" {
			destination += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, destination, http.StatusFound)
	}
}

// consoleMovedToSettings sends an open instance's owner, whose console
// moved to Settings, from a console page to the same thing there. The
// console's data and changes aren't theirs any more.
func (h *Handler) consoleMovedToSettings(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.auth == nil || h.auth.IsEnabled() {
			next.ServeHTTP(w, r)
			return
		}
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, ownerSettingsFor(r.URL.Path), http.StatusFound)
	})
}

// ownerSettingsFor is where a console page went in an owner's Settings.
func ownerSettingsFor(path string) string {
	under := func(prefixes ...string) bool {
		for _, prefix := range prefixes {
			if path == prefix || strings.HasPrefix(path, strings.TrimSuffix(prefix, "/")+"/") {
				return true
			}
		}
		return false
	}
	switch {
	case under(views.AdminContactsPath, "/admin/contacts"):
		return views.OwnerDiagnosticsPath + "/contacts"
	case under(views.AdminLabelsPath, "/admin/labels"):
		return views.OwnerDiagnosticsPath + "/labels"
	case under(views.AdminOperationsPath, "/admin/operations"):
		return "/settings/operations"
	case under("/admin/security", auth.ManagementAccountPath):
		return "/settings/security"
	case under(views.AdminAvatarsPath, "/admin/avatars"):
		tab := path
		for _, prefix := range []string{views.AdminAvatarsPath, "/admin/avatars/"} {
			tab = strings.TrimPrefix(tab, prefix)
		}
		if tab == path || strings.Contains(strings.Trim(tab, "/"), "/") {
			tab = ""
		}
		return views.OwnerAvatarDiagnosticsPath + url.PathEscape(strings.Trim(tab, "/"))
	}
	return views.OwnerAvatarDiagnosticsPath
}
