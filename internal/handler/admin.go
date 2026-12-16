package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// handleAdminRedirect opens the console on its first section: the
// Overview for an administrator, the diagnostics in open mode's local
// workspace.
func (h *Handler) handleAdminRedirect(w http.ResponseWriter, r *http.Request) {
	target := views.AdminAvatarsPath
	if user := auth.GetCurrentUser(r.Context()); user != nil && user.IsManagement() {
		target = views.AdminOverviewPath
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (h *Handler) handleAdmin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	activeTab, ok := adminAvatarTab(r)
	if !ok {
		http.NotFound(w, r)
		return
	}

	scope, err := h.adminWebmailScope(ctx, r.URL.Query().Get("user_id"))
	if errors.Is(err, errAdminWebmailScopeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	avatarStatus, err := h.avatarStatus(ctx, scope)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_admin_status"), http.StatusInternalServerError)
		return
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionAvatars, Scope: avatarStatus.Scope,
		Content: views.AdminPage(avatarStatus, activeTab),
	})
}

func (h *Handler) handleAdminContacts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope, err := h.adminWebmailScope(ctx, r.URL.Query().Get("user_id"))
	if errors.Is(err, errAdminWebmailScopeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	var data views.AdminContactsData
	if h.ownedMailbox != nil && scope.SelectedUserID == "" {
		data, err = h.adminContactsEveryone(ctx, scope)
	} else {
		data.Status, err = h.contactAdminStatus(ctx, scope)
	}
	if err != nil {
		log.Printf("admin contacts: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_contact_admin_status"), http.StatusInternalServerError)
		return
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionContacts, Scope: data.Status.Scope,
		Content: views.AdminContactsPage(data),
	})
}

// adminContactsEveryone is the Contacts page for everyone when each person
// has their own store: whose contacts don't sync comes from the health
// snapshots and the backfill's state from memory, so no person's store is
// opened. Choosing a person reads theirs.
func (h *Handler) adminContactsEveryone(ctx context.Context, scope models.AdminWebmailScope) (views.AdminContactsData, error) {
	summary, err := h.db.SummarizeUserHealth(ctx)
	if err != nil {
		return views.AdminContactsData{}, err
	}
	people, total, err := h.db.ListUserHealthPeople(ctx, storage.UserHealthNeedContacts, views.AdminDiagnosticsPeopleLimit)
	if err != nil {
		return views.AdminContactsData{}, err
	}
	data := views.AdminContactsData{Everyone: &views.AdminDiagnosticsEveryone{Summary: summary, People: people, More: total - len(people)}}
	data.Status.Scope = scope
	data.Status.Backfill = h.ownedMailbox.getContactBackfillState()
	return data, nil
}

func (h *Handler) handleAdminLabels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope, err := h.adminWebmailScope(ctx, r.URL.Query().Get("user_id"))
	if errors.Is(err, errAdminWebmailScopeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	// Labels are read from one person's data at a time; until someone is
	// chosen the page only asks for a person.
	labelStatus := models.LabelAdminStatus{Scope: scope}
	if !views.AdminLabelsNeedPerson(scope) {
		labelStatus, err = h.labelAdminStatus(ctx, scope)
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_label_admin_status"), http.StatusInternalServerError)
		return
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionLabels, Scope: labelStatus.Scope,
		Content: views.AdminLabelsPage(labelStatus),
	})
}

func (h *Handler) handleAdminSecurity(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Server exceptions are policy settings now, on the Default policy's
	// Security tab.
	if r.URL.Query().Get("tab") == "exceptions" {
		http.Redirect(w, r, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabSecurity), http.StatusFound)
		return
	}
	stepUpRequired := false
	verification := views.AdminSecurityVerificationData{}
	if h.auth != nil && h.auth.Config().Enabled {
		access, accessErr := h.auth.GetSecuritySettingsAccess(ctx, auth.GetSessionToken(r))
		switch {
		case accessErr == nil:
			stepUpRequired = !access.StepUpFresh
			if stepUpRequired {
				verification = adminSecurityVerificationViewData(
					ctx, access, "/admin/security",
					r.URL.Query().Get("verification_required") == "1",
				)
			}
		case errors.Is(accessErr, auth.ErrSecuritySessionInvalid):
			auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			return
		default:
			log.Printf("admin mail security: verify session: %v", accessErr)
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_verify_admin_session"), http.StatusInternalServerError)
			return
		}
	}
	data := models.MailSecurityAdminData{
		ActionBase:       "/admin/security",
		StepUpRequired:   stepUpRequired,
		VerifiesOnSubmit: true,
		CSRFTokens:       map[string]string{},
		ReadOnly:         !views.AdminCan(ctx, authz.SecurityChange),
	}
	if err := h.addOutboundProxyData(ctx, &data, "/admin/security"); err != nil {
		log.Printf("admin mail security: load proxies: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_mail_security_exceptions"), http.StatusInternalServerError)
		return
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionMailSecurity,
		Content: views.AdminSecurityPage(data, verification),
	})
}

// The owner of personal and open mode changes the server exceptions in
// Settings, Security, which writes the Default policy: there are no
// administrators, and no other policies to choose from. In managed mode
// they're changed on the Policies pages.

func (h *Handler) handleAddHTTPDiscoveryException(w http.ResponseWriter, r *http.Request) {
	h.addServerException(w, r, models.MailSecurityExceptionHTTPDiscovery)
}

func (h *Handler) handleAddPlaintextTransportException(w http.ResponseWriter, r *http.Request) {
	h.addServerException(w, r, models.MailSecurityExceptionPlaintextTransport)
}

func (h *Handler) handleAddPrivateTargetException(w http.ResponseWriter, r *http.Request) {
	h.addServerException(w, r, models.MailSecurityExceptionPrivateTarget)
}

// addServerException adds the domain, or the protocol, host and port, the
// form sent to the Default policy's exceptions of kind, once the owner
// confirmed the risk.
func (h *Handler) addServerException(w http.ResponseWriter, r *http.Request, kind string) {
	ctx := r.Context()
	if !h.requireRecentAdminSecurityStepUp(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		h.redirectAdminSecurity(w, r, "", i18n.T(ctx, "auth.admin.form_invalid"))
		return
	}
	if r.FormValue("acknowledge") != "yes" {
		h.redirectAdminSecurity(w, r, "", i18n.T(ctx, "auth.admin.exception.confirm_risk"))
		return
	}
	// The messages for an entry that isn't one, and for one not saved.
	messages := map[string][2]string{
		models.MailSecurityExceptionHTTPDiscovery:      {"auth.admin.exception.domain_invalid", "auth.admin.exception.http_failed"},
		models.MailSecurityExceptionPlaintextTransport: {"auth.admin.exception.plaintext_invalid", "auth.admin.exception.plaintext_failed"},
		models.MailSecurityExceptionPrivateTarget:      {"auth.admin.exception.private_invalid", "auth.admin.exception.private_failed"},
	}[kind]
	invalid, failed := messages[0], messages[1]
	entry := r.FormValue("domain")
	if kind != models.MailSecurityExceptionHTTPDiscovery {
		port, err := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
		if err != nil {
			h.redirectAdminSecurity(w, r, "", i18n.T(ctx, invalid))
			return
		}
		entry = storage.ServerExceptionEntry(r.FormValue("protocol"), r.FormValue("host"), port)
	}
	entry, err := storage.NormalizeServerException(kind, entry)
	if err != nil {
		h.redirectAdminSecurity(w, r, "", i18n.T(ctx, invalid))
		return
	}
	item := serverExceptionItem(kind, entry)
	recorded := h.withAdminAudit(ctx, exceptionAuditEvent("security.exception_added", "", kind, item.Protocol, item.Host, item.Port))
	if err := h.mailAllowlistDB().AddServerException(recorded, kind, entry, h.userID(ctx)); err != nil {
		log.Printf("mail security: add %s %s: %v", kind, entry, err)
		h.redirectAdminSecurity(w, r, "", i18n.T(ctx, failed))
		return
	}
	h.restartAccountsUsingServerException(ctx, kind, entry)
	switch kind {
	case models.MailSecurityExceptionHTTPDiscovery:
		h.redirectAdminSecurity(w, r, i18n.T(ctx, "auth.admin.exception.http_added", "domain", entry), "")
	case models.MailSecurityExceptionPlaintextTransport:
		h.redirectAdminSecurity(w, r, i18n.T(ctx, "auth.admin.exception.plaintext_added", "protocol", strings.ToUpper(item.Protocol), "target", item.Host+":"+strconv.Itoa(item.Port)), "")
	default:
		h.redirectAdminSecurity(w, r, i18n.T(ctx, "auth.admin.exception.private_added", "protocol", strings.ToUpper(item.Protocol), "target", item.Host+":"+strconv.Itoa(item.Port)), "")
	}
}

// handleRemoveServerException takes the kind and entry the form sent off
// the Default policy's exceptions.
func (h *Handler) handleRemoveServerException(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !h.requireRecentAdminSecurityStepUp(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		h.redirectAdminSecurity(w, r, "", i18n.T(ctx, "auth.admin.form_invalid"))
		return
	}
	kind := r.FormValue("kind")
	entry, err := storage.NormalizeServerException(kind, r.FormValue("entry"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	item := serverExceptionItem(kind, entry)
	recorded := h.withAdminAudit(ctx, exceptionAuditEvent("security.exception_removed", "", kind, item.Protocol, item.Host, item.Port))
	if err := h.mailAllowlistDB().RemoveServerException(recorded, kind, entry, h.userID(ctx)); err != nil {
		log.Printf("mail security: remove %s %s: %v", kind, entry, err)
		h.redirectAdminSecurity(w, r, "", i18n.T(ctx, "auth.admin.exception.revoke_failed"))
		return
	}
	h.restartAccountsUsingServerException(ctx, kind, entry)
	h.redirectAdminSecurity(w, r, i18n.T(ctx, "auth.admin.exception.revoked"), "")
}

func (h *Handler) requireRecentAdminSecurityStepUp(w http.ResponseWriter, r *http.Request) bool {
	if h.auth == nil || !h.auth.Config().Enabled {
		return true
	}
	personal := mailSecuritySurfaceIsOwner(r.Context())
	var err error
	if personal {
		err = h.auth.RequireRecentSecurityStepUp(r.Context(), auth.GetSessionToken(r))
	} else {
		// The admin console: the same rule as every administrative change.
		user, session := auth.GetCurrentUser(r.Context()), auth.GetCurrentSession(r.Context())
		err = auth.ErrAdministratorRequired
		if user != nil && session != nil {
			err = h.auth.RequireAdministratorPermission(r.Context(), user.ID, session.ID, authz.SecurityChange)
		}
	}
	switch {
	case err == nil:
		return true
	case errors.Is(err, auth.ErrAdministratorRequired):
		http.Error(w, i18n.T(r.Context(), "server.error.admin_access_required"), http.StatusForbidden)
	case errors.Is(err, auth.ErrRecentStepUpRequired) && personal:
		// The security settings page asks the owner to verify first.
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
	case errors.Is(err, auth.ErrRecentStepUpRequired):
		h.redirectAdminSecurityToVerify(w, r)
	case errors.Is(err, auth.ErrSecuritySessionInvalid):
		auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
		if personal {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		} else {
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		}
	default:
		log.Printf("admin mail security: verify sensitive action: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_verify_admin_session"), http.StatusInternalServerError)
	}
	return false
}

func (h *Handler) redirectAdminSecurity(w http.ResponseWriter, r *http.Request, notice, message string) {
	if mailSecuritySurfaceIsOwner(r.Context()) {
		values := url.Values{}
		if notice != "" {
			values.Set("mail_notice", notice)
		}
		if message != "" {
			values.Set("mail_error", message)
		}
		http.Redirect(w, r, "/settings/security?"+values.Encode()+"#mail-security", http.StatusSeeOther)
		return
	}
	// The admin page shows the result as a toast.
	h.setAdminFlashSuccess(w, notice)
	h.setAdminFlashError(w, message)
	http.Redirect(w, r, h.adminSecurityTarget(r, url.Values{}), http.StatusSeeOther)
}

// redirectAdminSecurityToVerify returns to the admin page with its
// verification open, saying why the change waits for it.
func (h *Handler) redirectAdminSecurityToVerify(w http.ResponseWriter, r *http.Request) {
	h.setAdminFlashError(w, i18n.T(r.Context(), "auth.admin.verify.exceptions"))
	http.Redirect(w, r, h.adminSecurityTarget(r, url.Values{"verification_required": {"1"}}), http.StatusSeeOther)
}

// adminSecurityTarget is the admin Proxies page with values in its query.
func (h *Handler) adminSecurityTarget(r *http.Request, values url.Values) string {
	target := "/admin/security"
	if query := values.Encode(); query != "" {
		target += "?" + query
	}
	return target
}

func normalizePrivateTargetHost(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		value = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
	}
	return strings.ToLower(strings.TrimSuffix(value, "."))
}

func validPrivateTargetHost(host string) bool {
	if host == "" || len(host) > 253 || strings.ContainsAny(host, "/@?#% ") {
		return false
	}
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Zone() == ""
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, char := range label {
			if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '-' {
				continue
			}
			return false
		}
	}
	return true
}

func (h *Handler) handleContactAdminStatus(w http.ResponseWriter, r *http.Request) {
	scope, err := h.adminWebmailScope(r.Context(), r.URL.Query().Get("user_id"))
	if errors.Is(err, errAdminWebmailScopeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	status, err := h.contactAdminStatus(r.Context(), scope)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_contact_admin_status"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

func (h *Handler) handleLabelAdminStatus(w http.ResponseWriter, r *http.Request) {
	scope, err := h.adminWebmailScope(r.Context(), r.URL.Query().Get("user_id"))
	if errors.Is(err, errAdminWebmailScopeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	status, err := h.labelAdminStatus(r.Context(), scope)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_label_admin_status"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

var errAdminWebmailScopeNotFound = errors.New("webmail account is not available")

func (h *Handler) adminWebmailScope(ctx context.Context, selectedUserID string) (models.AdminWebmailScope, error) {
	users, err := h.db.ListAdminWebmailUsers(ctx)
	if err != nil {
		return models.AdminWebmailScope{}, err
	}
	scope := models.AdminWebmailScope{Users: users}
	selectedUserID = strings.TrimSpace(selectedUserID)
	if selectedUserID == "" {
		return scope, nil
	}
	for _, user := range users {
		if user.ID == selectedUserID {
			scope.SelectedUserID = user.ID
			scope.SelectedUsername = user.Username
			return scope, nil
		}
	}
	return models.AdminWebmailScope{}, errAdminWebmailScopeNotFound
}

func (h *Handler) labelAdminStatus(ctx context.Context, scope models.AdminWebmailScope) (models.LabelAdminStatus, error) {
	if h.ownedMailbox != nil {
		return h.ownedLabelAdminStatus(ctx, scope)
	}
	var status models.LabelAdminStatus
	var err error
	if scope.SelectedUserID == "" {
		status, err = h.db.GetInstanceLabelAdminStatus(ctx)
	} else {
		status, err = h.db.GetLabelAdminStatus(ctx, scope.SelectedUserID)
	}
	status.Scope = scope
	return status, err
}

func (h *Handler) contactAdminStatus(ctx context.Context, scope models.AdminWebmailScope) (models.ContactAdminStatus, error) {
	if h.ownedMailbox != nil {
		return h.ownedContactAdminStatus(ctx, scope)
	}
	var status models.ContactAdminStatus
	var err error
	if scope.SelectedUserID == "" {
		status, err = h.db.GetInstanceContactAdminStatus(ctx)
	} else {
		status, err = h.db.GetContactAdminStatus(ctx, scope.SelectedUserID)
	}
	if err != nil {
		return status, err
	}
	status.Scope = scope
	status.Backfill = h.getContactBackfillState()
	running := h.contactSyncRunningAccounts()
	for i := range status.AccountSync {
		status.AccountSync[i].Running = running[status.AccountSync[i].AccountID]
	}
	return status, nil
}

func (h *Handler) handleForceContactBackfill(w http.ResponseWriter, r *http.Request) {
	scope, err := h.adminWebmailScope(r.Context(), r.URL.Query().Get("user_id"))
	if errors.Is(err, errAdminWebmailScopeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	started := false
	if h.ownedMailbox != nil {
		started = h.startOwnedContactBackfill(r.Context(), scope)
	} else {
		started = h.startContactBackfill(context.WithoutCancel(r.Context()), scope.SelectedUserID, scope.SelectedUsername, currentUsername(r.Context()))
	}
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		if !started {
			w.WriteHeader(http.StatusConflict)
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"started": started})
		return
	}
	target := views.AdminContactsPath
	if ownerDiagnosticsRequest(r) {
		target = views.OwnerDiagnosticsPath + "/contacts"
	} else if scope.SelectedUserID != "" {
		target += "?user_id=" + url.QueryEscape(scope.SelectedUserID)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (h *Handler) startInstanceContactBackfill(ctx context.Context) bool {
	return h.startContactBackfill(ctx, "", "", "")
}

// startContactBackfill adds the people a person has written to as
// contacts, for selectedUserID or everyone when it's "". It runs for up to
// ten minutes, and the Jobs page can stop it; forUsername and startedBy
// name the person and the administrator there.
func (h *Handler) startContactBackfill(ctx context.Context, selectedUserID, forUsername, startedBy string) bool {
	h.contactBackfillMu.Lock()
	if h.contactBackfillState.InProgress {
		h.contactBackfillMu.Unlock()
		return false
	}
	var userIDs []string
	var listErr error
	if selectedUserID == "" {
		userIDs, listErr = h.db.ListContactBackfillUserIDs(ctx)
	} else {
		userIDs = []string{selectedUserID}
	}
	if listErr != nil {
		userIDs = nil
		log.Printf("contacts: list users for manual backfill: %v", listErr)
	}
	total := 0
	for _, userID := range userIDs {
		userTotal, countErr := h.db.CountObservedContactBackfillCandidates(ctx, userID)
		if countErr != nil {
			log.Printf("contacts: count manual backfill candidates for user %s: %v", userID, countErr)
			continue
		}
		total += userTotal
	}
	state := models.ContactBackfillState{InProgress: true, Total: total, StartedAt: time.Now().UTC()}
	h.contactBackfillState = state
	backfillCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	h.contactBackfillJobID = h.jobs.start(models.AdminJobContactCheck, selectedUserID, forUsername, startedBy, cancel, false)
	h.contactBackfillMu.Unlock()
	h.publishInstanceContactBackfill(state)
	h.jobs.progress(h.contactJobID(), 0, total)

	for _, userID := range userIDs {
		message := "Instance contact backfill requested"
		if selectedUserID != "" {
			message = "Webmail account contact backfill requested"
		}
		_ = h.db.LogContactActivity(ctx, userID, "backfill_forced", "", message, 0)
	}
	go func() {
		defer cancel()
		processedBeforeUser := 0
		backfillErr := listErr
		for _, userID := range userIDs {
			processedForUser := 0
			backfillErr = h.db.BackfillObservedContactsWithProgress(backfillCtx, userID, func(processed int) {
				processedForUser = processed
				h.contactBackfillMu.Lock()
				h.contactBackfillState.Processed = processedBeforeUser + processed
				state := h.contactBackfillState
				jobID := h.contactBackfillJobID
				h.contactBackfillMu.Unlock()
				h.publishInstanceContactBackfill(state)
				h.jobs.progress(jobID, state.Processed, state.Total)
			})
			processedBeforeUser += processedForUser
			if backfillErr != nil {
				backfillErr = fmt.Errorf("backfill user %s: %w", userID, backfillErr)
				break
			}
		}
		h.contactBackfillMu.Lock()
		h.contactBackfillState.InProgress = false
		h.contactBackfillState.FinishedAt = time.Now().UTC()
		switch {
		case errors.Is(backfillErr, context.Canceled):
			h.contactBackfillState.LastError = ""
		case backfillErr != nil:
			h.contactBackfillState.LastError = backfillErr.Error()
			log.Printf("contacts: manual backfill failed: %v", backfillErr)
		default:
			h.contactBackfillState.LastError = ""
			h.contactBackfillState.Processed = h.contactBackfillState.Total
		}
		state := h.contactBackfillState
		h.contactBackfillMu.Unlock()
		h.publishInstanceContactBackfill(state)
		h.finishContactJob(backfillErr)
	}()
	return true
}

// contactJobID is the running contact check's id on the Jobs page.
func (h *Handler) contactJobID() string {
	h.contactBackfillMu.RLock()
	defer h.contactBackfillMu.RUnlock()
	return h.contactBackfillJobID
}

// finishContactJob ends the contact check's row on the Jobs page: stopped
// when it was canceled, failed with err, or done.
func (h *Handler) finishContactJob(err error) {
	h.contactBackfillMu.Lock()
	jobID := h.contactBackfillJobID
	h.contactBackfillJobID = ""
	h.contactBackfillMu.Unlock()
	switch {
	case err == nil:
		h.jobs.finish(jobID, models.AdminJobDone, "")
	case errors.Is(err, context.Canceled):
		h.jobs.finish(jobID, models.AdminJobStopped, "")
	default:
		h.jobs.finish(jobID, models.AdminJobFailed, err.Error())
	}
}

func (h *Handler) getContactBackfillState() models.ContactBackfillState {
	h.contactBackfillMu.RLock()
	defer h.contactBackfillMu.RUnlock()
	return h.contactBackfillState
}

func (h *Handler) publishContactBackfill(userID string, state models.ContactBackfillState) {
	if h.syncer == nil {
		return
	}
	h.syncer.Events().Publish(mail.Event{Type: mail.EventContactBackfill, UserID: userID, Payload: map[string]any{"user_id": userID, "backfill": state}})
}

func (h *Handler) publishInstanceContactBackfill(state models.ContactBackfillState) {
	if h.syncer == nil {
		return
	}
	h.syncer.Events().Publish(mail.Event{
		Type:      mail.EventContactBackfill,
		AdminOnly: true,
		Payload:   map[string]any{"backfill": state},
	})
}

func adminAvatarTab(r *http.Request) (string, bool) {
	tab := r.PathValue("tab")
	if tab == "" {
		return "overview", true
	}
	switch tab {
	case "overview", "senders", "providers", "events":
		return tab, true
	default:
		return "", false
	}
}
