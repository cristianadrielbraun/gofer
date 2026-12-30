package handler

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// adminPolicyTabs are the Default policy's tabs, by the category of the
// settings each holds. A tab with no setting yet isn't shown. A tab for
// settings people see takes the name and address of the Settings section
// they see them in, so administrators find a setting where people do.
var adminPolicyTabs = []struct {
	tab      string
	category policy.Category
	label    string
	// section is the Settings section the tab matches, for its icon.
	section string
}{
	{views.AdminPolicyTabSecurity, policy.CategorySecurity, "settings.section.security.title", "security"},
	{views.AdminPolicyTabAccounts, policy.CategoryAccounts, "settings.section.accounts.title", "accounts"},
	{views.AdminPolicyTabSync, policy.CategorySync, "settings.section.sync.title", "sync"},
	{views.AdminPolicyTabAppearance, policy.CategoryAppearance, "settings.section.appearance.title", "appearance"},
	{views.AdminPolicyTabRegional, policy.CategoryRegional, "settings.section.regional.title", "regional"},
	{views.AdminPolicyTabComposeDisplay, policy.CategoryComposeDisplay, "settings.section.compose-display.title", "compose-display"},
	{views.AdminPolicyTabAdvanced, policy.CategoryAdvanced, "settings.section.advanced.title", "advanced"},
	{views.AdminPolicyTabExportImport, policy.CategoryData, "settings.section.export-import.title", "export-import"},
	{views.AdminPolicyTabBranding, policy.CategoryBranding, "admin.policies.tab.branding", "branding"},
}

// adminPolicySettings are the settings the Policies page changes, by key,
// and how: in the row, or in a dialog of its own. A declared setting
// without either isn't shown until it has one.
var adminPolicySettings = map[string]string{
	policy.MFARequired.Key:               views.AdminPolicyDialogTwoFactor,
	policy.SignInMethods.Key:             views.AdminPolicyDialogOptions,
	policy.OwnProxies.Key:                views.AdminPolicyDialogOwnProxies,
	policy.PasswordMinimumLength.Key:     views.AdminPolicyRowChoice,
	policy.SessionIdleTimeout.Key:        views.AdminPolicyRowChoice,
	policy.SessionLifetime.Key:           views.AdminPolicyRowChoice,
	policy.MailAllowedServers.Key:        views.AdminPolicyDialogList,
	policy.MailAllowedDomains.Key:        views.AdminPolicyDialogList,
	policy.MailAllowedProviders.Key:      views.AdminPolicyDialogList,
	policy.MailDiscoveryOverHTTP.Key:     views.AdminPolicyDialogList,
	policy.MailUnencryptedServers.Key:    views.AdminPolicyDialogList,
	policy.MailPrivateServers.Key:        views.AdminPolicyDialogList,
	policy.MailProxies.Key:               views.AdminPolicyDialogList,
	policy.MailAccountTypes.Key:          views.AdminPolicyDialogOptions,
	policy.MailMaxAccounts.Key:           views.AdminPolicyRowChoice,
	policy.MailExport.Key:                views.AdminPolicyRowChoice,
	policy.CalendarSubscriptions.Key:     views.AdminPolicyRowChoice,
	policy.WebPush.Key:                   views.AdminPolicyRowChoice,
	policy.Jitsi.Key:                     views.AdminPolicyRowChoice,
	policy.MeetingServers.Key:            views.AdminPolicyDialogList,
	policy.OwnMeetingServers.Key:         views.AdminPolicyRowChoice,
	policy.AIAccess.Key:                  views.AdminPolicyRowChoice,
	policy.MinSyncInterval.Key:           views.AdminPolicyRowChoice,
	policy.MaxKeepContent.Key:            views.AdminPolicyRowChoice,
	policy.KeepContentMaxMessageSize.Key: views.AdminPolicyRowChoice,
	policy.KeepContentOverLimit.Key:      views.AdminPolicyRowChoice,
	policy.GroupConversations.Key:        views.AdminPolicyRowChoice,
	policy.ThemeMode.Key:                 views.AdminPolicyRowChoice,
	policy.ThemeStyle.Key:                views.AdminPolicyRowChoice,
	policy.Language.Key:                  views.AdminPolicyRowChoice,
	policy.DateFormat.Key:                views.AdminPolicyRowChoice,
	policy.TimeFormat.Key:                views.AdminPolicyRowChoice,
	policy.WeekStart.Key:                 views.AdminPolicyRowChoice,
	policy.MailImport.Key:                views.AdminPolicyRowChoice,
	policy.ProfileTransfer.Key:           views.AdminPolicyRowChoice,
	policy.TranslationProviders.Key:      views.AdminPolicyDialogOptions,
	policy.ServerName.Key:                views.AdminPolicyRowText,
	policy.SignInMessage.Key:             views.AdminPolicyRowText,
	policy.SupportLink.Key:               views.AdminPolicyRowText,
}

// adminPolicyInRow reports whether a setting is changed in its row, with
// no dialog of its own.
func adminPolicyInRow(setting *policy.Setting) bool {
	shown := adminPolicySettings[setting.Key]
	return shown == views.AdminPolicyRowChoice || shown == views.AdminPolicyRowText
}

func (h *Handler) registerAdminPolicyRoutes(adminRoute adminRouteFunc) {
	adminRoute("GET "+views.AdminDefaultPolicyPath, authz.PoliciesRead, h.handleDefaultPolicy(views.AdminPolicyTabSecurity))
	for _, tab := range adminPolicyTabs {
		if tab.tab != views.AdminPolicyTabSecurity {
			adminRoute("GET "+views.AdminDefaultPolicyTabPath(tab.tab), authz.PoliciesRead, h.handleDefaultPolicy(tab.tab))
		}
	}
	adminRoute("GET "+views.AdminDefaultPolicyPath+"/settings/{key}", authz.PoliciesManage, h.handleDefaultPolicySettingDialog)
	adminRoute("POST "+views.AdminDefaultPolicyPath+"/settings/{key}", authz.PoliciesManage, h.handleSetDefaultPolicySetting)
	// The Sign-in page's control moved here.
	adminRoute("GET /admin/security/sign-in", authz.PoliciesRead, redirectAdminPage(views.AdminDefaultPolicyPath))
	adminRoute("GET /admin/security/sign-in/two-factor", authz.PoliciesRead, redirectAdminPage(views.AdminPolicySettingPath(policy.MFARequired.Key)))
}

// adminPolicySettingsTab reports whether tab is one of the tabs of
// settings that has an address of its own: all but the first.
func adminPolicySettingsTab(tab string) bool {
	for _, candidate := range adminPolicyTabs {
		if candidate.tab == tab {
			return tab != views.AdminPolicyTabSecurity
		}
	}
	return false
}

// adminPolicyTabOf is the tab a setting is on.
func adminPolicyTabOf(setting *policy.Setting) string {
	for _, tab := range adminPolicyTabs {
		if tab.category == setting.Category {
			return tab.tab
		}
	}
	return views.AdminPolicyTabSecurity
}

// adminPolicySettingFor is the shown setting with key.
func adminPolicySettingFor(key string) (*policy.Setting, bool) {
	if _, shown := adminPolicySettings[key]; !shown {
		return nil, false
	}
	return policy.Lookup(key)
}

// adminDefaultPolicyExtras are what the page shows over a tab: a setting's
// dialog, and a change that was refused.
type adminDefaultPolicyExtras struct {
	status     int
	dialog     *views.AdminPolicySettingDialog
	listDialog *views.AdminPolicyListDialog
	pageError  string
	// verify opens verification, leading back to the dialog.
	verify bool
	// twoFactor and signIn ask before a change that newly requires
	// two-factor sign-in of people, or takes a way to sign in from them.
	twoFactor *views.AdminTwoFactorConfirm
	signIn    *views.AdminSignInMethodsConfirm
	// impact asks before a policy change that takes something else from
	// people who use it now.
	impact *views.AdminPolicyImpactConfirm
}

func (h *Handler) handleDefaultPolicy(tab string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.renderDefaultPolicy(w, r, tab, adminDefaultPolicyExtras{})
	}
}

func (h *Handler) handleDefaultPolicySettingDialog(w http.ResponseWriter, r *http.Request) {
	setting, ok := adminPolicySettingFor(r.PathValue("key"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	// A setting changed in its row has no dialog.
	if adminPolicyInRow(setting) {
		http.NotFound(w, r)
		return
	}
	if _, list := adminPolicyLists[setting.Key]; list {
		dialog, err := h.adminDefaultPolicyListDialog(r.Context(), actor, setting, "", "")
		if err != nil {
			h.adminPolicyLoadFailed(w, r, err)
			return
		}
		adminEditMeetingServer(dialog, r.URL.Query().Get("server"))
		h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{listDialog: dialog})
		return
	}
	dialog, err := h.adminPolicyDialog(r.Context(), actor, setting)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	// The row's switch opens the dialog with the choice it was turned to.
	if setting == policy.OwnProxies {
		switch r.URL.Query().Get("value") {
		case "true":
			dialog.OwnProxiesAllowed = true
		case "false":
			dialog.OwnProxiesAllowed = false
		}
	}
	h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{dialog: dialog})
}

func (h *Handler) adminPolicyLoadFailed(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	if admin.CodeOf(err) == admin.CodeForbidden {
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	}
	log.Printf("load the Default policy: %v", err)
	http.Error(w, i18n.T(ctx, "server.error.failed_to_load_policies"), http.StatusInternalServerError)
}

// renderDefaultPolicy draws one tab of the Default policy: each setting,
// its value, and where the value comes from.
func (h *Handler) renderDefaultPolicy(w http.ResponseWriter, r *http.Request, tab string, extras adminDefaultPolicyExtras) {
	ctx := r.Context()
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	effective, err := h.auth.DefaultPolicy(ctx, actor.UserID)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	data := views.AdminDefaultPolicyData{
		Tab: tab, Dialog: extras.dialog, ListDialog: extras.listDialog,
		TwoFactorConfirm: extras.twoFactor, SignInMethodsConfirm: extras.signIn, PolicyImpactConfirm: extras.impact,
	}
	for _, candidate := range adminPolicyTabs {
		shown := false
		for _, setting := range policy.Settings() {
			if _, ok := adminPolicySettings[setting.Key]; ok && setting.Category == candidate.category {
				shown = true
			}
		}
		if shown {
			data.Tabs = append(data.Tabs, views.AdminPolicyTab{Tab: candidate.tab, Label: i18n.T(ctx, candidate.label), Section: candidate.section})
		}
	}
	detail, err := h.adminService().Policy(ctx, actor, policy.DefaultID)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	for _, setting := range policy.Settings() {
		if _, ok := adminPolicySettings[setting.Key]; !ok || adminPolicyTabOf(setting) != tab {
			continue
		}
		resolved := effective.Get(setting)
		row, err := h.adminPolicyRow(ctx, actor, setting, resolved, detail.Policy.Version)
		row = adminPolicyRowForRole(ctx, setting, row)
		if err != nil {
			h.adminPolicyLoadFailed(w, r, err)
			return
		}
		if row.Reset, err = adminDefaultPolicyReset(ctx, setting, resolved, detail.Policy.Version); err != nil {
			h.adminPolicyLoadFailed(w, r, err)
			return
		}
		data.Settings = append(data.Settings, row)
	}

	returnTo := views.AdminDefaultPolicyTabPath(tab)
	if extras.dialog != nil {
		returnTo = views.AdminPolicySettingPath(extras.dialog.Key)
	}
	if extras.listDialog != nil {
		returnTo = views.AdminPolicySettingPath(extras.listDialog.Key)
	}
	verification, stepUp, ok := h.adminStepUpVerification(w, r, returnTo, extras.verify)
	if !ok {
		return
	}
	data.Verifying = stepUp && verification.Open
	h.renderAdminPage(w, r, adminStatus(extras.status), views.AdminShellPage{
		Section:      views.AdminSectionPolicies,
		Content:      views.AdminDefaultPolicyPage(data, verification),
		Toasts:       adminErrorToasts(extras.pageError),
		DialogReturn: views.AdminDefaultPolicyTabPath(tab),
	})
}

// adminPolicyCanChange reports whether the administrator's role may change
// setting on a policy: security settings take policies.manage_security
// too, since they change how people sign in and what their mail reaches.
func adminPolicyCanChange(ctx context.Context, setting *policy.Setting) bool {
	if !views.AdminCan(ctx, authz.PoliciesManage) {
		return false
	}
	return setting.Category != policy.CategorySecurity || views.AdminCan(ctx, authz.PoliciesManageSecurity)
}

// adminPolicyRowForRole leaves only the value in row when the
// administrator's role may not change setting.
func adminPolicyRowForRole(ctx context.Context, setting *policy.Setting, row views.AdminPolicySetting) views.AdminPolicySetting {
	if adminPolicyCanChange(ctx, setting) {
		return row
	}
	row.Control, row.EditPath, row.Reset, row.Lock = views.AdminPolicyControl{}, "", nil, nil
	return row
}

// adminPolicyRow is a setting's row: its value in words and what to know
// about it now. Whether the Default policy sets it shows in its reset
// button, so the row doesn't say where the value comes from. A setting
// that allows something or doesn't has a switch, and one with a few
// choices a dropdown; version is the Default policy's, sent with them.
// Two-factor sign-in and stopping people's own proxies open their dialog
// to say what they'll do first.
func (h *Handler) adminPolicyRow(ctx context.Context, actor admin.Actor, setting *policy.Setting, resolved policy.Resolved, version int64) (views.AdminPolicySetting, error) {
	row := views.AdminPolicySetting{
		Key: setting.Key, Label: i18n.T(ctx, setting.Label), Help: i18n.T(ctx, setting.Help), Detail: adminPolicyDetail(ctx, setting),
		Enforced: resolved.Source.Enforced, EditPath: views.AdminPolicySettingPath(setting.Key),
		Locked: resolved.Locked && setting.Preference != "",
	}
	control := views.AdminPolicyControl{
		Action: row.EditPath, CSRFToken: auth.CSRFToken(ctx, http.MethodPost, row.EditPath), Version: version,
		Locked: row.Locked,
	}
	if _, list := adminPolicyLists[setting.Key]; list {
		row.Value = adminPolicyListText(ctx, setting, resolved.Value)
		return row, nil
	}
	if adminPolicySettings[setting.Key] == views.AdminPolicyRowText {
		text, _ := resolved.Value.(string)
		row.Value = text
		control.Kind, control.Current = views.AdminPolicyControlText, text
		switch setting {
		case policy.ServerName:
			control.MaxLength = policy.MaxServerNameLength
		case policy.SignInMessage:
			control.Kind, control.MaxLength = views.AdminPolicyControlTextArea, policy.MaxSignInMessageLength
		case policy.SupportLink:
			control.Placeholder = i18n.T(ctx, "admin.policy.setting.support_link.placeholder")
		}
		row.Control = control
		return row, nil
	}
	if adminPolicySettings[setting.Key] == views.AdminPolicyRowChoice {
		row.Value = adminPolicyValueLabel(ctx, setting, resolved.Value)
		raw, err := setting.Encode(resolved.Value)
		if err != nil {
			return row, err
		}
		current := strings.TrimSpace(string(raw))
		if adminAllowsOrNot(setting) {
			control.Kind, control.On = views.AdminPolicyControlSwitch, current == "true"
		} else {
			control.Kind, control.Current = views.AdminPolicyControlSelect, current
			control.Choices = adminWithCurrentChoice(adminPolicyChoiceViews(ctx, setting), current, row.Value)
		}
		row.Control = control
		row.Lock = adminPolicyLockFor(setting, control, current)
		return row, nil
	}
	if options, ok := adminOptionSettings[setting.Key]; ok {
		allowed, _ := resolved.Value.([]string)
		row.Value = adminOptionsText(ctx, setting, options.offered(h, ctx), allowed)
	}
	switch setting {
	case policy.MFARequired:
		preview, err := h.auth.PreviewInstanceMFAPolicy(ctx, actor.UserID)
		if err != nil {
			return row, err
		}
		row.Value = i18n.T(ctx, "admin.sign_in.two_factor.administrators")
		if resolved.Value == true {
			row.Value = i18n.T(ctx, "admin.sign_in.two_factor.everyone")
		}
		// Who would have to set up an authenticator app shows in the dialog,
		// before requiring it of everyone; under a row that may not require
		// it of them, the count would mislead.
		if updated := preview.Policy.UpdatedAt; updated != nil {
			row.Changed = adminPolicyChanged(ctx, adminTimeText(ctx, *updated), preview.UpdatedByUsername)
		}
		control.Kind, control.On = views.AdminPolicyControlSwitch, resolved.Value == true
		control.ConfirmValues, control.ConfirmPath = []string{"true", "false"}, row.EditPath
		row.Control = control
	case policy.OwnProxies:
		row.Value = i18n.T(ctx, "admin.policies.own_proxies.off")
		if resolved.Value == true {
			row.Value = i18n.T(ctx, "admin.policies.own_proxies.on")
		}
		control.Kind, control.On = views.AdminPolicyControlSwitch, resolved.Value == true
		control.ConfirmValues, control.ConfirmPath = []string{"false"}, row.EditPath
		row.Control = control
	case policy.SignInMethods:
		counts, err := h.auth.CantSignInByPolicy(ctx, actor.UserID)
		if err != nil {
			return row, err
		}
		adminCantSignInNote(ctx, &row, counts[policy.DefaultID])
	}
	return row, nil
}

// adminDefaultPolicyReset takes a Default policy setting that isn't its
// built-in default back to it, or is nil for one that is. A list is
// emptied; a setting kept where it lives, such as two-factor sign-in,
// goes through its dialog, since going back changes who can do what.
func adminDefaultPolicyReset(ctx context.Context, setting *policy.Setting, resolved policy.Resolved, version int64) (*views.AdminPolicyReset, error) {
	current, err := setting.Encode(resolved.Value)
	if err != nil {
		return nil, err
	}
	builtin, err := setting.Encode(setting.Default())
	if err != nil {
		return nil, err
	}
	if string(current) == string(builtin) {
		return nil, nil
	}
	action := views.AdminPolicySettingPath(setting.Key)
	reset := &views.AdminPolicyReset{
		Action: action, CSRFToken: auth.CSRFToken(ctx, http.MethodPost, action), Version: version,
		Tooltip: i18n.T(ctx, "admin.policies.reset_builtin"),
	}
	switch _, list := adminPolicyLists[setting.Key]; {
	case list:
		reset.Op = string(auth.MailListClear)
	case setting.Adapted():
		reset.Href = action + "?value=" + url.QueryEscape(string(builtin))
	}
	return reset, nil
}

// resetDefaultPolicySetting takes one of the Default policy's settings
// back to its built-in default by removing the value it stores. A setting
// kept where it lives has no stored value to remove: its dialog changes it.
func (h *Handler) resetDefaultPolicySetting(w http.ResponseWriter, r *http.Request, actor admin.Actor, setting *policy.Setting) {
	ctx := r.Context()
	if setting.Adapted() {
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, i18n.T(ctx, "auth.admin.form_invalid"), false, nil)
		return
	}
	version, _ := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	_, err := h.adminService().SetPolicyValues(ctx, actor, policy.DefaultID, version, adminChoiceChanges(setting, "", false),
		adminTwoFactorChoice(r), adminSignInMethodsChoice(r), adminPolicyImpactChoice(r))
	h.finishDefaultPolicyChange(w, r, actor, setting, err)
}

// adminAllowsOrNot reports whether a setting's only choices are allowing
// something or not, which a switch changes.
func adminAllowsOrNot(setting *policy.Setting) bool {
	choices := adminPolicyChoices[setting.Key]
	return len(choices) == 2 && &choices[0] == &adminAllowedChoices[0]
}

// adminTimeText is a time as the console writes it, in the reader's
// language.
func adminTimeText(ctx context.Context, at time.Time) string {
	return i18n.Dates(ctx).ShortDateTime(at.Local())
}

func adminPolicyChanged(ctx context.Context, when, by string) string {
	if by == "" {
		return i18n.T(ctx, "admin.policies.changed", "when", when)
	}
	return i18n.T(ctx, "admin.policies.changed_by", "when", when, "user", by)
}

// adminPolicyDialog is a setting's dialog, saying what changing it does.
func (h *Handler) adminPolicyDialog(ctx context.Context, actor admin.Actor, setting *policy.Setting) (*views.AdminPolicySettingDialog, error) {
	action := views.AdminPolicySettingPath(setting.Key)
	dialog := &views.AdminPolicySettingDialog{
		Kind: adminPolicySettings[setting.Key], Key: setting.Key, Action: action,
		Title: i18n.T(ctx, setting.Label), Help: adminPolicyHelpInFull(ctx, setting),
		CSRFToken: auth.CSRFToken(ctx, http.MethodPost, action),
	}
	if dialog.Kind == views.AdminPolicyDialogOptions {
		detail, err := h.adminService().Policy(ctx, actor, policy.DefaultID)
		if err != nil {
			return nil, err
		}
		allowed, _ := adminStoredOptions(setting, detail.Values)
		h.adminOptionsDialog(ctx, dialog, setting, allowed)
		dialog.Version = detail.Policy.Version
		return dialog, nil
	}
	switch setting {
	case policy.MFARequired:
		preview, err := h.auth.PreviewInstanceMFAPolicy(ctx, actor.UserID)
		if err != nil {
			return nil, err
		}
		dialog.TwoFactor = views.AdminSignInData{
			Everyone: preview.Policy.MFA.RequiresAllUsers(), WithoutAppTotal: preview.WithoutAppTotal, SessionsToEnd: preview.SessionsToEnd,
		}
		for _, person := range preview.WithoutApp {
			dialog.TwoFactor.WithoutApp = append(dialog.TwoFactor.WithoutApp, views.AdminSignInPerson{ID: person.ID, Username: person.Username})
		}
	case policy.OwnProxies:
		effective, err := h.auth.DefaultPolicy(ctx, actor.UserID)
		if err != nil {
			return nil, err
		}
		dialog.OwnProxiesAllowed = effective.Bool(policy.OwnProxies)
		if dialog.OwnProxyPeople, dialog.OwnProxies, err = h.db.CountOwnOutboundProxies(ctx); err != nil {
			return nil, err
		}
	}
	return dialog, nil
}

// handleSetDefaultPolicySetting changes one of the Default policy's
// settings, through the code that owns it where it lives.
func (h *Handler) handleSetDefaultPolicySetting(w http.ResponseWriter, r *http.Request) {
	setting, ok := adminPolicySettingFor(r.PathValue("key"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	if _, list := adminPolicyLists[setting.Key]; list {
		h.changeAdminPolicyList(w, r, actor, policy.DefaultID, setting)
		return
	}
	if r.PostFormValue("reset") == "1" {
		h.resetDefaultPolicySetting(w, r, actor, setting)
		return
	}
	switch adminPolicySettings[setting.Key] {
	case views.AdminPolicyRowChoice:
		h.setDefaultPolicyChoice(w, r, actor, setting)
		return
	case views.AdminPolicyRowText:
		h.setDefaultPolicyText(w, r, actor, setting)
		return
	case views.AdminPolicyDialogOptions:
		h.setDefaultPolicyOptions(w, r, actor, setting)
		return
	}
	switch setting {
	case policy.MFARequired:
		h.setDefaultPolicyTwoFactor(w, r, actor)
	case policy.OwnProxies:
		h.setDefaultPolicyOwnProxies(w, r, actor)
	}
}

// refuseDefaultPolicyChange shows the setting's dialog again with why the
// change didn't go through, or verification when that's why. A setting
// changed in its row shows its tab with why.
func (h *Handler) refuseDefaultPolicyChange(w http.ResponseWriter, r *http.Request, actor admin.Actor, setting *policy.Setting, status int, message string, verify bool, edit func(*views.AdminPolicySettingDialog)) {
	if adminPolicyInRow(setting) {
		h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{status: status, pageError: message, verify: verify})
		return
	}
	dialog, err := h.adminPolicyDialog(r.Context(), actor, setting)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	if edit != nil {
		edit(dialog)
	}
	h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{status: status, dialog: dialog, pageError: message, verify: verify})
}

// setDefaultPolicyChoice sets one of the Default policy's settings that
// has a fixed set of choices, such as how long sessions last. A choice it
// doesn't have is refused.
func (h *Handler) setDefaultPolicyChoice(w http.ResponseWriter, r *http.Request, actor admin.Actor, setting *policy.Setting) {
	ctx := r.Context()
	value := strings.TrimSpace(r.PostFormValue("value"))
	known := false
	for _, choice := range adminPolicyChoices[setting.Key] {
		known = known || choice.value == value
	}
	if !known {
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, i18n.T(ctx, "auth.admin.form_invalid"), false, nil)
		return
	}
	version, _ := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	_, err := h.adminService().SetPolicyValues(ctx, actor, policy.DefaultID, version, adminChoiceChanges(setting, value, r.PostFormValue("locked") == "1"),
		adminTwoFactorChoice(r), adminSignInMethodsChoice(r), adminPolicyImpactChoice(r))
	h.finishDefaultPolicyChange(w, r, actor, setting, err)
}

// setDefaultPolicyText sets one of the Default policy's settings written
// as text, such as the sign-in page's message. Empty text takes it back to
// none; text the setting doesn't take is refused, saying why.
func (h *Handler) setDefaultPolicyText(w http.ResponseWriter, r *http.Request, actor admin.Actor, setting *policy.Setting) {
	ctx := r.Context()
	raw, err := json.Marshal(r.PostFormValue("value"))
	if err != nil {
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, i18n.T(ctx, "auth.admin.form_invalid"), false, nil)
		return
	}
	cleaned, err := setting.Decode(raw)
	if err != nil {
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, i18n.T(ctx, setting.Label+".invalid"), false, nil)
		return
	}
	change := policy.ValueChange{Key: setting.Key}
	if cleaned != "" {
		if change.JSON, err = json.Marshal(cleaned); err != nil {
			h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, i18n.T(ctx, "auth.admin.form_invalid"), false, nil)
			return
		}
	}
	version, _ := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	_, err = h.adminService().SetPolicyValues(ctx, actor, policy.DefaultID, version, []policy.ValueChange{change},
		adminTwoFactorChoice(r), adminSignInMethodsChoice(r), adminPolicyImpactChoice(r))
	h.finishDefaultPolicyChange(w, r, actor, setting, err)
}

func (h *Handler) setDefaultPolicyTwoFactor(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	ctx := r.Context()
	var mfa auth.InstanceMFAPolicy
	switch r.PostFormValue("value") {
	case "true":
		mfa = auth.InstanceMFAPolicyAllUsers
	case "false":
		mfa = auth.InstanceMFAPolicyAdministrators
	default:
		h.refuseDefaultPolicyChange(w, r, actor, policy.MFARequired, http.StatusBadRequest, i18n.T(ctx, "auth.admin.sign_in.request_invalid"), false, nil)
		return
	}
	result, err := h.auth.SetInstanceMFAPolicy(ctx, auth.SetInstanceMFAPolicyOptions{
		ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, Policy: mfa,
	})
	switch {
	case err == nil:
	case admin.CodeOf(err) == admin.CodeForbidden:
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	case admin.CodeOf(err) == admin.CodeVerificationRequired:
		h.refuseDefaultPolicyChange(w, r, actor, policy.MFARequired, http.StatusForbidden, i18n.T(ctx, "auth.admin.verify.instance_policy"), true, nil)
		return
	default:
		log.Printf("change the instance two-factor policy: %v", err)
		h.refuseDefaultPolicyChange(w, r, actor, policy.MFARequired, http.StatusInternalServerError, i18n.T(ctx, "auth.admin.sign_in.change_failed"), false, nil)
		return
	}
	switch {
	case !result.Changed:
		h.setAdminFlashSuccess(w, i18n.T(ctx, "auth.admin.sign_in.unchanged"))
	case mfa.RequiresAllUsers():
		h.setAdminFlashSuccess(w, i18n.N(ctx, "auth.admin.sign_in.required_everyone", int(result.RevokedSessions), "count", i18n.Number(ctx, int(result.RevokedSessions))))
	default:
		h.setAdminFlashSuccess(w, i18n.T(ctx, "auth.admin.sign_in.required_administrators"))
	}
	redirectAdmin(w, r, views.AdminDefaultPolicyTabPath(adminPolicyTabOf(policy.MFARequired)))
}

func (h *Handler) setDefaultPolicyOwnProxies(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	ctx := r.Context()
	if h.ownedMailbox != nil {
		var cancel context.CancelFunc
		ctx, cancel = h.ownedAdminDiagnosticContext(ctx)
		defer cancel()
		r = r.WithContext(ctx)
	}
	setting := policy.OwnProxies
	var allowed bool
	switch r.PostFormValue("value") {
	case "true":
		allowed = true
	case "false":
	default:
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, i18n.T(ctx, "auth.admin.form_invalid"), false, nil)
		return
	}
	if err := h.auth.RequireAdministratorPermission(ctx, actor.UserID, actor.SessionID, authz.SecurityChange); err != nil {
		if admin.CodeOf(err) == admin.CodeVerificationRequired {
			h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusForbidden, i18n.T(ctx, "admin.policies.verify"), true, nil)
			return
		}
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	}
	if err := h.validateMailSecurityAdministrator(ctx); err != nil {
		http.Error(w, i18n.T(ctx, "auth.admin.access_lost"), http.StatusForbidden)
		return
	}
	effective, err := h.auth.DefaultPolicy(ctx, actor.UserID)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	if effective.Bool(setting) == allowed {
		h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.policies.unchanged"))
		redirectAdmin(w, r, views.AdminDefaultPolicyTabPath(adminPolicyTabOf(setting)))
		return
	}
	recorded := h.withAdminAudit(ctx, audit.Event{
		Action:   "security.proxy_policy_changed",
		Target:   audit.Target{Kind: auditTargetInstance},
		Metadata: map[string]any{"people_may_add_proxies": allowed},
	})
	if err := h.db.SetPeopleMayAddOutboundProxies(recorded, allowed); err != nil {
		log.Printf("policies: set own proxies: %v", err)
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusInternalServerError, i18n.T(ctx, "admin.proxies.policy_failed"), false, nil)
		return
	}
	// The mailboxes of the people it changes it for reconnect: through the
	// default route, or back through their own proxies.
	if h.ownedMailbox != nil {
		h.checkMailRefusalsIfChanged(ctx)
	} else if !allowed {
		h.reconnectAllAccounts(ctx)
	}
	notice := "admin.proxies.policy_off"
	if allowed {
		notice = "admin.proxies.policy_on"
	}
	h.setAdminFlashSuccess(w, i18n.T(ctx, notice))
	redirectAdmin(w, r, views.AdminDefaultPolicyTabPath(adminPolicyTabOf(setting)))
}

// adminPolicyAddress is a Policies page verification can lead back to: the
// list, a tab of a policy, or one of its dialogs.
func adminPolicyAddress(path string) bool {
	if path == views.AdminPoliciesPath || path == views.AdminDefaultPolicyPath {
		return true
	}
	if rest, ok := strings.CutPrefix(path, views.AdminPoliciesPath+"/"); ok && !strings.HasPrefix(rest, policy.DefaultID+"/") {
		id, tab, _ := strings.Cut(rest, "/")
		if id == "" || !adminUserActionTargetID(id) {
			return false
		}
		switch tab {
		case "", views.AdminNamedPolicyTabAssigned, views.AdminNamedPolicyTabDetails, "assign", "delete":
			return true
		}
		if adminPolicySettingsTab(tab) {
			return true
		}
		key, ok := strings.CutPrefix(tab, "settings/")
		if !ok {
			return false
		}
		_, shown := adminNamedPolicySettingFor(key)
		return shown
	}
	rest, ok := strings.CutPrefix(path, views.AdminDefaultPolicyPath+"/")
	if !ok {
		return false
	}
	if adminPolicySettingsTab(rest) {
		return true
	}
	key, ok := strings.CutPrefix(rest, "settings/")
	if !ok {
		return false
	}
	_, shown := adminPolicySettingFor(key)
	return shown
}

// adminPolicyLockFor is the lock button of a preference's row, locking it
// at current, the value its control has; nil for any other setting.
func adminPolicyLockFor(setting *policy.Setting, control views.AdminPolicyControl, current string) *views.AdminPolicyLock {
	if setting.Preference == "" {
		return nil
	}
	return &views.AdminPolicyLock{Action: control.Action, CSRFToken: control.CSRFToken, Version: control.Version, Value: current, Locked: control.Locked}
}
