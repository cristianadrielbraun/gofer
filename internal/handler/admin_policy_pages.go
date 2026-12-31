package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// adminPolicyCandidatesShown is how many people the Assign dialog offers
// at once; a search narrows them. Groups are all offered.
const adminPolicyCandidatesShown = 30

// adminChoice is one value a setting can be set to, as it's stored (or
// "passkey", adminMFAPasskeyChoice), with its name and what it means as
// i18n keys. A choice without a detail says all in its name.
type adminChoice struct{ value, label, detail string }

// adminPolicyChoices are what a policy can set each setting to, with what
// each means. Two-factor sign-in's "passkey" sets both it and
// MFAPasskeyCounts.
var adminPolicyChoices = map[string][]adminChoice{
	policy.MFARequired.Key: {
		{adminMFAPasskeyChoice, "admin.policies.mfa.required_passkey", "admin.policies.mfa.required_passkey_help"},
		{"true", "admin.policies.mfa.required_app", "admin.mfa.option_totp_help"},
		{"false", "admin.policies.mfa.not_required", "admin.policies.mfa.not_required_help"},
	},
	policy.OwnProxies.Key: {
		{"true", "admin.policies.own_proxies.on", "admin.proxies.policy_on_detail"},
		{"false", "admin.policies.own_proxies.off", "admin.proxies.policy_off_detail"},
	},
	policy.SessionIdleTimeout.Key:    adminLengthChoices(policy.SessionIdleTimeout),
	policy.SessionLifetime.Key:       adminLengthChoices(policy.SessionLifetime),
	policy.PasswordMinimumLength.Key: adminPasswordLengthChoices(15, 16, 20, 24, 32, 64),
	policy.MailMaxAccounts.Key:       adminAccountLimitChoices(0, 1, 2, 3, 5, 10, 20, 50),
	policy.MailExport.Key:            adminAllowedChoices,
	policy.CalendarSubscriptions.Key: adminAllowedChoices,
	policy.WebPush.Key:               adminAllowedChoices,
	policy.Jitsi.Key:                 adminAllowedChoices,
	policy.OwnMeetingServers.Key:     adminAllowedChoices,
	policy.AIAccess.Key:              adminAllowedChoices,
	policy.MinSyncInterval.Key:       adminMinSyncIntervalChoices(0, 5, 10, 15, 30),
	policy.MaxKeepContent.Key: {
		{`"` + policy.KeepContentWhenOpened + `"`, "admin.policies.max_keep_content.when_opened", ""},
		{`"days:30"`, "admin.policies.max_keep_content.days_30", ""},
		{`"days:90"`, "admin.policies.max_keep_content.days_90", ""},
		{`"days:365"`, "admin.policies.max_keep_content.days_365", ""},
		{`"` + policy.KeepContentAll + `"`, "admin.policies.max_keep_content.all", ""},
	},
	policy.KeepContentMaxMessageSize.Key: adminKeepContentSizeChoices(5, 10, 25, 50, 64),
	policy.KeepContentOverLimit.Key:      adminAllowedChoices,
	policy.GroupConversations.Key: {
		{"true", "admin.policies.group_conversations.on", ""},
		{"false", "admin.policies.group_conversations.off", ""},
	},
	policy.ThemeMode.Key: {
		{`"light"`, "settings.appearance.mode.light", ""},
		{`"dark"`, "settings.appearance.mode.dark", ""},
	},
	policy.ThemeStyle.Key: {
		{`"classic"`, "settings.appearance.classic", "settings.appearance.classic_description"},
		{`"minimal"`, "settings.appearance.minimal", "settings.appearance.minimal_description"},
		{`"express"`, "settings.appearance.express", "settings.appearance.express_description"},
	},
	policy.Language.Key:        adminRegionalChoices(policy.Language),
	policy.DateFormat.Key:      adminRegionalChoices(policy.DateFormat),
	policy.TimeFormat.Key:      adminRegionalChoices(policy.TimeFormat),
	policy.WeekStart.Key:       adminRegionalChoices(policy.WeekStart),
	policy.MailImport.Key:      adminAllowedChoices,
	policy.ProfileTransfer.Key: adminAllowedChoices,
}

// adminAllowedChoices are a setting that allows something or doesn't.
var adminAllowedChoices = []adminChoice{
	{"true", "admin.policies.allowed", ""},
	{"false", "admin.policies.not_allowed", ""},
}

// adminMinSyncIntervalChoices are the shortest sync intervals offered, in
// minutes, 0 for no minimum. They're the intervals Settings offers.
func adminMinSyncIntervalChoices(minutes ...int) []adminChoice {
	choices := make([]adminChoice, 0, len(minutes))
	for _, m := range minutes {
		raw, err := policy.MinSyncInterval.Encode(m)
		if err != nil {
			panic(fmt.Sprintf("handler: a minimum of %d minutes doesn't encode: %v", m, err))
		}
		choices = append(choices, adminChoice{value: string(raw), label: "admin.policies.min_sync_interval." + strconv.Itoa(m)})
	}
	return choices
}

// adminKeepContentSizeChoices are the size limits offered for kept mail, in
// MB, each named by its size. 64 MB is the largest message Gofer opens.
func adminKeepContentSizeChoices(sizes ...int) []adminChoice {
	choices := make([]adminChoice, 0, len(sizes))
	for _, size := range sizes {
		raw, err := policy.KeepContentMaxMessageSize.Encode(size)
		if err != nil {
			panic(fmt.Sprintf("handler: a size limit of %d MB doesn't encode: %v", size, err))
		}
		choices = append(choices, adminChoice{value: string(raw), label: "admin.policies.keep_content_size." + strconv.Itoa(size)})
	}
	return choices
}

// adminAccountLimitChoices are the most accounts offered, 0 for no limit,
// each named by its number. The setting takes any number up to 1000;
// these are the ones people pick.
func adminAccountLimitChoices(limits ...int) []adminChoice {
	choices := make([]adminChoice, 0, len(limits))
	for _, limit := range limits {
		raw, err := policy.MailMaxAccounts.Encode(limit)
		if err != nil {
			panic(fmt.Sprintf("handler: a limit of %d accounts doesn't encode: %v", limit, err))
		}
		choices = append(choices, adminChoice{value: string(raw), label: "admin.policies.max_accounts." + strconv.Itoa(limit)})
	}
	return choices
}

// adminPasswordLengthChoices are the password minimums offered, each named
// by its number of characters. The setting takes any number from 15 to
// 64; these are the ones people pick.
func adminPasswordLengthChoices(lengths ...int) []adminChoice {
	choices := make([]adminChoice, 0, len(lengths))
	for _, length := range lengths {
		raw, err := policy.PasswordMinimumLength.Encode(length)
		if err != nil {
			panic(fmt.Sprintf("handler: a password minimum of %d doesn't encode: %v", length, err))
		}
		choices = append(choices, adminChoice{value: string(raw), label: "admin.policies.password_length." + strconv.Itoa(length)})
	}
	return choices
}

// adminLengthChoices are a session length's choices, shortest first, each
// named by its length.
func adminLengthChoices(setting *policy.Setting) []adminChoice {
	choices := make([]adminChoice, 0, len(setting.Options))
	for _, option := range setting.Options {
		raw, err := setting.Encode(option)
		if err != nil {
			panic(fmt.Sprintf("handler: %s's choice %q doesn't encode: %v", setting.Key, option, err))
		}
		choices = append(choices, adminChoice{value: string(raw), label: "admin.policies.length." + option})
	}
	return choices
}

// adminRegionalChoices are a regional preference's choices, which Settings
// names: their labels are written as people see them there, with
// adminChoiceText.
func adminRegionalChoices(setting *policy.Setting) []adminChoice {
	choices := make([]adminChoice, 0, len(setting.Options))
	for _, option := range setting.Options {
		raw, err := setting.Encode(option)
		if err != nil {
			panic(fmt.Sprintf("handler: %s's choice %q doesn't encode: %v", setting.Key, option, err))
		}
		choices = append(choices, adminChoice{value: string(raw)})
	}
	return choices
}

// adminChoiceText is what a choice of the setting with key is called: a
// regional preference's as Settings names it, else its label.
func adminChoiceText(ctx context.Context, key string, choice adminChoice) string {
	if setting, ok := policy.Lookup(key); ok && setting.Category == policy.CategoryRegional {
		var value string
		if err := json.Unmarshal([]byte(choice.value), &value); err == nil {
			return views.RegionalChoiceLabel(ctx, setting.Preference, value)
		}
	}
	return i18n.T(ctx, choice.label)
}

// adminPolicyChoiceViews are setting's choices as a dialog shows them.
func adminPolicyChoiceViews(ctx context.Context, setting *policy.Setting) []views.AdminPolicyChoice {
	var choices []views.AdminPolicyChoice
	for _, choice := range adminPolicyChoices[setting.Key] {
		shown := views.AdminPolicyChoice{Value: choice.value, Label: adminChoiceText(ctx, setting.Key, choice)}
		if choice.detail != "" {
			shown.Detail = i18n.T(ctx, choice.detail)
		}
		choices = append(choices, shown)
	}
	return choices
}

func (h *Handler) registerAdminPolicyPageRoutes(adminRoute adminRouteFunc) {
	adminRoute("GET "+views.AdminPoliciesPath, authz.PoliciesRead, h.handleAdminPolicies)
	adminRoute("GET "+views.AdminPoliciesPath+"/{$}", authz.PoliciesRead, h.handleAdminPolicies)
	adminRoute("POST "+views.AdminPoliciesPath, authz.PoliciesManage, h.handleCreateAdminPolicy)
	adminRoute("POST "+views.AdminPoliciesPath+"/{policyID}/move", authz.PoliciesManage, h.handleMoveAdminPolicy)
	adminRoute("GET "+views.AdminPoliciesPath+"/{policyID}", authz.PoliciesRead, h.handleNamedPolicy(adminNamedPolicyExtras{}))
	adminRoute("GET "+views.AdminPoliciesPath+"/{policyID}/{tab}", authz.PoliciesRead, h.handleNamedPolicyTab)
	adminRoute("GET "+views.AdminPoliciesPath+"/{policyID}/settings/{key}", authz.PoliciesManage, h.handleNamedPolicySettingDialog)
	adminRoute("POST "+views.AdminPoliciesPath+"/{policyID}/settings/{key}", authz.PoliciesManage, h.handleSetNamedPolicySetting)
	adminRoute("POST "+views.AdminPoliciesPath+"/{policyID}/assign", authz.PoliciesManage, h.handleChangeAdminPolicyAssignments(true))
	adminRoute("POST "+views.AdminPoliciesPath+"/{policyID}/unassign", authz.PoliciesManage, h.handleChangeAdminPolicyAssignments(false))
	adminRoute("POST "+views.AdminPoliciesPath+"/{policyID}/"+views.AdminNamedPolicyTabDetails, authz.PoliciesManage, h.handleUpdateAdminPolicy)
	adminRoute("POST "+views.AdminPoliciesPath+"/{policyID}/delete", authz.PoliciesManage, h.handleDeleteAdminPolicy)
}

// adminPoliciesExtras are what the Policies list shows over itself: the
// New policy dialog as it was sent, and a change that was refused.
type adminPoliciesExtras struct {
	status     int
	form       views.AdminGroupForm
	createOpen bool
	lookupOpen bool
	pageError  string
	// signIn asks before a new order takes a way to sign in from people.
	signIn *views.AdminSignInMethodsConfirm
	// impact asks before a policy change that takes something else from
	// people who use it now.
	impact *views.AdminPolicyImpactConfirm
}

func (h *Handler) handleAdminPolicies(w http.ResponseWriter, r *http.Request) {
	h.renderAdminPolicies(w, r, adminPoliciesExtras{})
}

func (h *Handler) renderAdminPolicies(w http.ResponseWriter, r *http.Request, extras adminPoliciesExtras) {
	ctx := r.Context()
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	summaries, err := h.adminService().ListPolicies(ctx, actor)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	data := views.AdminPoliciesData{
		Form: extras.form, CreateOpen: extras.createOpen, LookupOpen: extras.lookupOpen,
		CreateCSRF:           auth.CSRFToken(ctx, http.MethodPost, views.AdminPoliciesPath),
		SignInMethodsConfirm: extras.signIn, PolicyImpactConfirm: extras.impact,
	}
	cantSignIn, err := h.auth.CantSignInByPolicy(ctx, actor.UserID)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	if data.LookupOpen {
		if err := h.adminPolicyLookupPeople(ctx, actor, r.URL.Query().Get("q"), &data); err != nil {
			h.adminPolicyLoadFailed(w, r, err)
			return
		}
	}
	named := 0
	for _, summary := range summaries {
		if !summary.Default {
			named++
		}
	}
	for _, summary := range summaries {
		row := views.AdminPolicyRow{
			ID: summary.ID, Name: summary.Name, Description: summary.Description, Priority: summary.Priority,
			Settings: summary.Settings, Groups: summary.Groups, People: summary.People,
			CantSignIn: cantSignIn[summary.ID],
		}
		if summary.Default {
			row.Name = i18n.T(ctx, "admin.policies.default_name")
			row.Description = i18n.T(ctx, "admin.policies.default_description")
			data.Default = row
			continue
		}
		row.First, row.Last = summary.Priority == 1, summary.Priority == named
		row.MoveAction = views.AdminPolicyPath(summary.ID, "move")
		row.MoveCSRF = auth.CSRFToken(ctx, http.MethodPost, row.MoveAction)
		data.Policies = append(data.Policies, row)
	}
	verification, stepUp, ok := h.adminStepUpVerification(w, r, views.AdminPoliciesPath, extras.pageError != "")
	if !ok {
		return
	}
	data.Verifying = stepUp && verification.Open
	h.renderAdminPage(w, r, adminStatus(extras.status), views.AdminShellPage{
		Section:      views.AdminSectionPolicies,
		Content:      views.AdminPoliciesPage(data, verification),
		Toasts:       adminErrorToasts(extras.pageError),
		DialogReturn: views.AdminPoliciesPath,
	})
}

func (h *Handler) handleCreateAdminPolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	form := views.AdminGroupForm{Name: r.PostFormValue("name"), Description: r.PostFormValue("description")}
	created, err := h.adminService().CreatePolicy(ctx, actor, form.Name, form.Description)
	if err == nil {
		h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.policies.created", "policy", created.Name))
		redirectAdmin(w, r, views.AdminPolicyPath(created.ID, ""))
		return
	}
	extras := adminPoliciesExtras{form: form, createOpen: true, status: http.StatusBadRequest}
	if !adminPolicyFormError(ctx, err, &extras.form) {
		extras.status, extras.pageError = adminPolicyRefusal(ctx, err, "creating")
		extras.createOpen = extras.status != http.StatusForbidden
	}
	h.renderAdminPolicies(w, r, extras)
}

// adminPolicyFormError puts a refused name or description on its field,
// and says whether it did.
func adminPolicyFormError(ctx context.Context, err error, form *views.AdminGroupForm) bool {
	switch {
	case errors.Is(err, policy.ErrNameTaken):
		form.NameError = i18n.T(ctx, "admin.policies.error.name_taken")
	case errors.Is(err, policy.ErrNameInvalid):
		form.NameError = i18n.T(ctx, "admin.groups.error.name_invalid")
	case errors.Is(err, policy.ErrDescriptionLong):
		form.DescriptionError = i18n.T(ctx, "admin.groups.error.description_invalid")
	default:
		return false
	}
	return true
}

// adminPolicyRefusal is the status and message for a change to policies
// that didn't go through for a reason no field shows.
func adminPolicyRefusal(ctx context.Context, err error, doing string) (int, string) {
	switch admin.CodeOf(err) {
	case admin.CodeForbidden:
		return http.StatusForbidden, i18n.T(ctx, "server.error.admin_access_required")
	case admin.CodeVerificationRequired:
		return http.StatusForbidden, i18n.T(ctx, "admin.policies.verify")
	case admin.CodeStale:
		return http.StatusConflict, i18n.T(ctx, "admin.policies.error.stale")
	case admin.CodeUnavailable:
		return http.StatusConflict, i18n.T(ctx, "admin.policies.error.unavailable")
	case admin.CodeInvalid:
		return http.StatusBadRequest, i18n.T(ctx, "admin.policies.error.invalid")
	case admin.CodeTooMany:
		return http.StatusBadRequest, i18n.N(ctx, "admin.groups.error.too_many", admin.MaxBulkPeople, "count", i18n.Number(ctx, admin.MaxBulkPeople))
	case admin.CodeSignInMethods:
		return http.StatusConflict, adminSignInMethodsRefusal(ctx, err)
	case admin.CodePolicyImpact:
		return http.StatusConflict, adminPolicyImpactRefusal(ctx, err)
	}
	log.Printf("%s a policy: %v", doing, err)
	return http.StatusInternalServerError, i18n.T(ctx, "admin.groups.error.failed")
}

// handleMoveAdminPolicy moves a policy one place up or down the order.
func (h *Handler) handleMoveAdminPolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	service := h.adminService()
	summaries, err := service.ListPolicies(ctx, actor)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	var order []string
	for _, summary := range summaries {
		if !summary.Default {
			order = append(order, summary.ID)
		}
	}
	at := -1
	for i, id := range order {
		if id == r.PathValue("policyID") {
			at = i
		}
	}
	to := at - 1
	if r.PostFormValue("move") == "down" {
		to = at + 1
	}
	if at < 0 || to < 0 || to >= len(order) {
		redirectAdmin(w, r, views.AdminPoliciesPath)
		return
	}
	order[at], order[to] = order[to], order[at]
	if err := service.ReorderPolicies(ctx, actor, order, adminSignInMethodsChoice(r), adminPolicyImpactChoice(r)); err != nil {
		if confirm := adminPolicyImpactConfirmation(ctx, r, err); confirm != nil {
			h.renderAdminPolicies(w, r, adminPoliciesExtras{impact: confirm})
			return
		}
		if confirm := adminSignInMethodsConfirmation(ctx, r, err); confirm != nil {
			h.renderAdminPolicies(w, r, adminPoliciesExtras{signIn: confirm})
			return
		}
		status, message := adminPolicyRefusal(ctx, err, "moving")
		h.renderAdminPolicies(w, r, adminPoliciesExtras{status: status, pageError: message})
		return
	}
	redirectAdmin(w, r, views.AdminPoliciesPath)
}

// adminNamedPolicyExtras are what a named policy's page shows over its
// tab: a dialog open, the details as they were sent, and a refusal.
type adminNamedPolicyExtras struct {
	status     int
	tab        string
	setting    string
	assignOpen bool
	deleteOpen bool
	details    *views.AdminGroupForm
	pageError  string
	verify     bool
	// listTyped and listError are an entry a list's dialog refused, and
	// why.
	listTyped string
	listError string
	// meetingServer is a meeting server that list's dialog refused.
	meetingServer *views.MeetingServerForm
	// twoFactor asks before a change that newly requires two-factor
	// sign-in of people.
	twoFactor *views.AdminTwoFactorConfirm
	// signIn asks before a change that takes a way to sign in from people
	// who use it.
	signIn *views.AdminSignInMethodsConfirm
	// impact asks before a policy change that takes something else from
	// people who use it now.
	impact *views.AdminPolicyImpactConfirm
	// options are what a dialog of checkboxes sent, shown again with
	// optionsError, why they were refused.
	options      []string
	optionsError string
}

// adminNamedPolicyTabs are a named policy's tabs: each category with a
// setting a named policy can set, then who it's assigned to and its
// details.
func adminNamedPolicyTabs(ctx context.Context) []views.AdminPolicyTab {
	var tabs []views.AdminPolicyTab
	for _, candidate := range adminPolicyTabs {
		for _, setting := range policy.Settings() {
			if _, shown := adminPolicySettings[setting.Key]; shown && !setting.InstanceOnly && setting.Category == candidate.category {
				tabs = append(tabs, views.AdminPolicyTab{Tab: candidate.tab, Label: i18n.T(ctx, candidate.label), Section: candidate.section})
				break
			}
		}
	}
	return append(tabs,
		views.AdminPolicyTab{Tab: views.AdminNamedPolicyTabAssigned, Label: i18n.T(ctx, "admin.policies.tab.assigned")},
		views.AdminPolicyTab{Tab: views.AdminNamedPolicyTabDetails, Label: i18n.T(ctx, "admin.policies.tab.details")},
	)
}

func (h *Handler) handleNamedPolicy(extras adminNamedPolicyExtras) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.renderNamedPolicy(w, r, extras)
	}
}

// handleNamedPolicyTab is a tab of a named policy's page, or one of the
// addresses that opens a dialog.
func (h *Handler) handleNamedPolicyTab(w http.ResponseWriter, r *http.Request) {
	extras := adminNamedPolicyExtras{tab: r.PathValue("tab")}
	switch extras.tab {
	case "assign":
		extras.tab, extras.assignOpen = views.AdminNamedPolicyTabAssigned, true
	case "delete":
		extras.tab, extras.deleteOpen = views.AdminNamedPolicyTabDetails, true
	}
	known := false
	for _, tab := range adminNamedPolicyTabs(r.Context()) {
		known = known || tab.Tab == extras.tab
	}
	if !known || extras.tab == views.AdminPolicyTabSecurity {
		http.NotFound(w, r)
		return
	}
	h.renderNamedPolicy(w, r, extras)
}

func (h *Handler) handleNamedPolicySettingDialog(w http.ResponseWriter, r *http.Request) {
	setting, ok := adminNamedPolicySettingFor(r.PathValue("key"))
	// A setting changed in its row has no dialog.
	if !ok || adminNamedRowChoice(setting) {
		http.NotFound(w, r)
		return
	}
	h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), setting: setting.Key})
}

// adminNamedPolicySettingFor is a setting a named policy can set.
func adminNamedPolicySettingFor(key string) (*policy.Setting, bool) {
	setting, ok := adminPolicySettingFor(key)
	if !ok || setting.InstanceOnly {
		return nil, false
	}
	_, choices := adminPolicyChoices[key]
	_, list := adminPolicyLists[key]
	_, options := adminOptionSettings[key]
	if !choices && !list && !options {
		return nil, false
	}
	return setting, true
}

// adminNamedRowChoice reports whether a named policy changes setting in
// its row, with a dropdown of its choices.
func adminNamedRowChoice(setting *policy.Setting) bool {
	_, choices := adminPolicyChoices[setting.Key]
	_, list := adminPolicyLists[setting.Key]
	_, options := adminOptionSettings[setting.Key]
	return choices && !list && !options
}

// renderNamedPolicy draws a named policy's page.
func (h *Handler) renderNamedPolicy(w http.ResponseWriter, r *http.Request, extras adminNamedPolicyExtras) {
	ctx := r.Context()
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	policyID := r.PathValue("policyID")
	if policyID == policy.DefaultID {
		redirectAdmin(w, r, views.AdminDefaultPolicyPath)
		return
	}
	detail, err := h.adminService().Policy(ctx, actor, policyID)
	switch admin.CodeOf(err) {
	case "":
	case admin.CodeUnavailable:
		if extras.pageError != "" {
			h.setAdminFlashError(w, extras.pageError)
			redirectAdmin(w, r, views.AdminPoliciesPath)
			return
		}
		http.NotFound(w, r)
		return
	default:
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	found := detail.Policy
	data := views.AdminNamedPolicyData{
		ID: found.ID, Name: found.Name, Description: found.Description, Priority: found.Priority, Version: found.Version,
		Tab: extras.tab, Tabs: adminNamedPolicyTabs(ctx),
		CreatedAt: found.CreatedAt, CreatedBy: h.adminUsername(ctx, found.CreatedBy),
		UpdatedAt: found.UpdatedAt, UpdatedBy: h.adminUsername(ctx, found.UpdatedBy),
		AssignOpen: extras.assignOpen, DeleteOpen: extras.deleteOpen, TwoFactorConfirm: extras.twoFactor, SignInMethodsConfirm: extras.signIn, PolicyImpactConfirm: extras.impact,
		Details: views.AdminGroupForm{Name: found.Name, Description: found.Description},
		CSRF: views.AdminNamedPolicyCSRF{
			Assign:   auth.CSRFToken(ctx, http.MethodPost, views.AdminPolicyPath(found.ID, "assign")),
			Unassign: auth.CSRFToken(ctx, http.MethodPost, views.AdminPolicyPath(found.ID, "unassign")),
			Details:  auth.CSRFToken(ctx, http.MethodPost, views.AdminPolicyPath(found.ID, views.AdminNamedPolicyTabDetails)),
			Delete:   auth.CSRFToken(ctx, http.MethodPost, views.AdminPolicyPath(found.ID, "delete")),
		},
	}
	if extras.details != nil {
		data.Details = *extras.details
	}
	assigned := map[string]bool{}
	for _, assignment := range detail.Assignments {
		target := adminPolicyTargetView(assignment.Target, assignment.Name)
		target.AddedAt, target.AddedBy = assignment.CreatedAt, assignment.CreatedByUsername
		data.Assigned = append(data.Assigned, target)
		assigned[target.Value] = true
	}
	values := map[string]policy.Value{}
	for _, value := range detail.Values {
		values[value.Key] = value
	}
	for _, setting := range policy.Settings() {
		if _, ok := adminNamedPolicySettingFor(setting.Key); !ok || adminPolicyTabOf(setting) != data.Tab {
			continue
		}
		row := adminPolicyRowForRole(ctx, setting, adminNamedPolicyRow(ctx, found, setting, values))
		if options, ok := adminOptionSettings[setting.Key]; ok {
			if allowed, set := adminStoredOptions(setting, detail.Values); set {
				row.Value = adminOptionsText(ctx, setting, options.offered(h, ctx), allowed)
			}
		}
		if setting == policy.SignInMethods {
			if err := h.adminNamedSignInMethodsRow(ctx, actor, found.ID, &row); err != nil {
				h.adminPolicyLoadFailed(w, r, err)
				return
			}
		}
		data.Settings = append(data.Settings, row)
		if setting.Key != extras.setting {
			continue
		}
		if _, list := adminPolicyLists[setting.Key]; list {
			if data.ListDialog, err = h.adminPolicyListDialog(ctx, found, setting, detail.Values, extras.listTyped, extras.listError); err != nil {
				h.adminPolicyLoadFailed(w, r, err)
				return
			}
			if extras.meetingServer != nil {
				data.ListDialog.MeetingServer = *extras.meetingServer
			} else {
				adminEditMeetingServer(data.ListDialog, r.URL.Query().Get("server"))
			}
		} else if _, options := adminOptionSettings[setting.Key]; options {
			data.Dialog = adminNamedPolicyDialog(ctx, found, setting, values)
			allowed, _ := adminStoredOptions(setting, detail.Values)
			if extras.optionsError != "" {
				allowed, data.Dialog.Current = extras.options, "set"
			}
			h.adminNamedOptionsDialog(ctx, data.Dialog, setting, allowed, extras.optionsError)
		}
	}
	if data.AssignOpen {
		if err := h.adminPolicyCandidates(ctx, actor, r.URL.Query().Get("q"), assigned, &data); err != nil {
			h.adminPolicyLoadFailed(w, r, err)
			return
		}
	}

	returnTo := views.AdminPolicyPath(found.ID, data.Tab)
	switch {
	case extras.setting != "":
		returnTo = views.AdminNamedPolicySettingPath(found.ID, extras.setting)
	case extras.assignOpen:
		returnTo = views.AdminPolicyAssignPath(found.ID, "")
	case extras.deleteOpen:
		returnTo = views.AdminPolicyPath(found.ID, "delete")
	}
	verification, stepUp, ok := h.adminStepUpVerification(w, r, returnTo, extras.verify || extras.pageError != "")
	if !ok {
		return
	}
	data.Verifying = stepUp && verification.Open
	h.renderAdminPage(w, r, adminStatus(extras.status), views.AdminShellPage{
		Section:      views.AdminSectionPolicies,
		Content:      views.AdminNamedPolicyPage(data, verification),
		Toasts:       adminErrorToasts(extras.pageError),
		DialogReturn: views.AdminPolicyPath(found.ID, data.Tab),
	})
}

// adminNamedPolicyRow is a setting's row on a named policy: its value, or
// that the policy leaves it to the ones after it. A setting with a fixed
// set of choices is changed in the row, "Not set" among them.
func adminNamedPolicyRow(ctx context.Context, found policy.Policy, setting *policy.Setting, values map[string]policy.Value) views.AdminPolicySetting {
	row := views.AdminPolicySetting{
		Key: setting.Key, Label: i18n.T(ctx, setting.Label), Help: i18n.T(ctx, setting.Help), Detail: adminPolicyDetail(ctx, setting),
		EditPath: views.AdminNamedPolicySettingPath(found.ID, setting.Key),
		Value:    i18n.T(ctx, "admin.policies.not_set"),
	}
	if adminNamedRowChoice(setting) {
		current := ""
		if _, ok := values[setting.Key]; ok {
			current = adminStoredChoice(setting, values)
		}
		row.Locked = values[setting.Key].Locked && setting.Preference != ""
		row.Control = views.AdminPolicyControl{
			Kind: views.AdminPolicyControlSelect, Action: row.EditPath, Version: found.Version, Current: current, Locked: row.Locked,
			CSRFToken: auth.CSRFToken(ctx, http.MethodPost, row.EditPath),
			Choices:   append([]views.AdminPolicyChoice{{Value: "", Label: row.Value}}, adminPolicyChoiceViews(ctx, setting)...),
		}
		row.Control.Choices = adminWithCurrentChoice(row.Control.Choices, current, adminPolicyChoiceLabel(ctx, setting.Key, json.RawMessage(current)))
		// Only a value can be locked: "Not set" leaves it to the policies
		// after this one.
		if current != "" {
			row.Lock = adminPolicyLockFor(setting, row.Control, current)
		}
	}
	if stored, ok := values[setting.Key]; ok {
		row.Reset = &views.AdminPolicyReset{
			Action: row.EditPath, CSRFToken: auth.CSRFToken(ctx, http.MethodPost, row.EditPath), Version: found.Version,
			Tooltip: i18n.T(ctx, "admin.policies.reset_not_set"),
		}
		if _, list := adminPolicyLists[setting.Key]; list {
			row.Reset.Op = string(auth.MailListClear)
		}
		row.Value = adminPolicyChoiceLabel(ctx, setting.Key, json.RawMessage(adminStoredChoice(setting, values)))
		if _, list := adminPolicyLists[setting.Key]; list {
			decoded, _ := setting.Decode(stored.JSON)
			row.Value = adminPolicyListText(ctx, setting, decoded)
		}
	}
	return row
}

// adminPolicyDetail is what else there is to know about a setting, shown
// in a tooltip after its description, or "" when its description says it
// all.
func adminPolicyDetail(ctx context.Context, setting *policy.Setting) string {
	if key := strings.TrimSuffix(setting.Help, ".help") + ".detail"; i18n.Has(key) {
		return i18n.T(ctx, key)
	}
	return ""
}

// adminPolicyHelpInFull is a setting's description with what else there
// is to know, for its dialog, which has room for all of it.
func adminPolicyHelpInFull(ctx context.Context, setting *policy.Setting) string {
	help, detail := i18n.T(ctx, setting.Help), adminPolicyDetail(ctx, setting)
	switch {
	case detail == "":
		return help
	case strings.HasSuffix(help, "。"):
		// Chinese and Japanese sentences follow each other without a space.
		return help + detail
	}
	return help + " " + detail
}

// adminWithCurrentChoice adds the value a setting has to its choices when
// it isn't one of them, such as a length set before the choices changed,
// so the dropdown shows what it is instead of nothing.
func adminWithCurrentChoice(choices []views.AdminPolicyChoice, current, label string) []views.AdminPolicyChoice {
	for _, choice := range choices {
		if choice.Value == current {
			return choices
		}
	}
	return append(choices, views.AdminPolicyChoice{Value: current, Label: label})
}

func adminPolicyChoiceLabel(ctx context.Context, key string, raw json.RawMessage) string {
	for _, choice := range adminPolicyChoices[key] {
		if strings.TrimSpace(string(raw)) == choice.value {
			return adminChoiceText(ctx, key, choice)
		}
	}
	return string(raw)
}

// adminNamedPolicyDialog is the dialog of a setting a named policy
// chooses with checkboxes; Current is "" while it leaves the setting to
// the policies after it.
func adminNamedPolicyDialog(ctx context.Context, found policy.Policy, setting *policy.Setting, values map[string]policy.Value) *views.AdminNamedPolicySettingDialog {
	action := views.AdminNamedPolicySettingPath(found.ID, setting.Key)
	dialog := &views.AdminNamedPolicySettingDialog{
		Key: setting.Key, Title: i18n.T(ctx, setting.Label), Help: adminPolicyHelpInFull(ctx, setting),
		Action: action, CSRFToken: auth.CSRFToken(ctx, http.MethodPost, action), Version: found.Version,
	}
	if _, ok := values[setting.Key]; ok {
		dialog.Current = adminStoredChoice(setting, values)
	}
	return dialog
}

// adminMFAPasskeyChoice is two-factor sign-in required, with a passkey
// enough: MFARequired and MFAPasskeyCounts both on.
const adminMFAPasskeyChoice = "passkey"

// adminStoredChoice is the choice a policy's stored values make for
// setting: two-factor sign-in reads its passkey companion with it.
func adminStoredChoice(setting *policy.Setting, values map[string]policy.Value) string {
	choice := strings.TrimSpace(string(values[setting.Key].JSON))
	if setting == policy.MFARequired && choice == "true" && strings.TrimSpace(string(values[policy.MFAPasskeyCounts.Key].JSON)) == "true" {
		return adminMFAPasskeyChoice
	}
	return choice
}

// adminChoiceChanges are the values a choice saves: two-factor sign-in
// saves its passkey companion with it, cleared unless a passkey is enough.
// A preference is locked with locked; nothing else can be.
func adminChoiceChanges(setting *policy.Setting, value string, locked bool) []policy.ValueChange {
	change := policy.ValueChange{Key: setting.Key}
	if setting != policy.MFARequired {
		if value != "" {
			change.JSON = json.RawMessage(value)
			change.Locked = locked && setting.Preference != ""
		}
		return []policy.ValueChange{change}
	}
	passkey := policy.ValueChange{Key: policy.MFAPasskeyCounts.Key}
	switch value {
	case "":
	case adminMFAPasskeyChoice:
		change.JSON, passkey.JSON = json.RawMessage(`true`), json.RawMessage(`true`)
	default:
		change.JSON = json.RawMessage(value)
	}
	return []policy.ValueChange{change, passkey}
}

// adminPolicyTargetView is a group or person as the page names them.
func adminPolicyTargetView(target policy.Target, name string) views.AdminPolicyTarget {
	return views.AdminPolicyTarget{Value: string(target.Kind) + ":" + target.ID, Group: target.Kind == policy.TargetGroup, ID: target.ID, Name: name}
}

// adminPolicyTargetsFrom reads the targets a form names, as "group:ID" or
// "user:ID", leaving out anything else. The store refuses an ID that names
// no group or webmail user.
func adminPolicyTargetsFrom(values []string) []policy.Target {
	var targets []policy.Target
	for _, value := range values {
		kind, id, ok := strings.Cut(strings.TrimSpace(value), ":")
		if !ok || id == "" || len(id) > 128 || strings.IndexFunc(id, unicode.IsControl) >= 0 {
			continue
		}
		switch policy.TargetKind(kind) {
		case policy.TargetGroup, policy.TargetUser:
			targets = append(targets, policy.Target{Kind: policy.TargetKind(kind), ID: id})
		}
	}
	return targets
}

// adminPolicyCandidates fills in the Assign dialog: the groups whose name
// holds search, then the people whose username does, leaving out the ones
// the policy has.
func (h *Handler) adminPolicyCandidates(ctx context.Context, actor admin.Actor, search string, assigned map[string]bool, data *views.AdminNamedPolicyData) error {
	data.AssignSearch = strings.TrimSpace(search)
	needle := strings.ToLower(data.AssignSearch)
	groups, err := h.adminService().ListGroups(ctx, actor)
	if err != nil {
		return err
	}
	for _, group := range groups {
		target := adminPolicyTargetView(policy.Target{Kind: policy.TargetGroup, ID: group.ID}, group.Name)
		if assigned[target.Value] || (needle != "" && !strings.Contains(strings.ToLower(group.Name), needle)) {
			continue
		}
		data.Candidates = append(data.Candidates, target)
	}
	page, err := h.auth.ListAdministratorUserPage(ctx, actor.UserID, actor.SessionID, auth.AdministratorUserQuery{
		Search: data.AssignSearch, Groupable: true, Limit: adminPolicyCandidatesShown + len(assigned),
	})
	if err != nil {
		return err
	}
	shown := 0
	for _, person := range page.Users {
		target := adminPolicyTargetView(policy.Target{Kind: policy.TargetUser, ID: person.ID}, person.Username)
		if assigned[target.Value] {
			continue
		}
		if shown == adminPolicyCandidatesShown {
			data.CandidatesMore = true
			break
		}
		target.Status = string(person.Status)
		data.Candidates = append(data.Candidates, target)
		shown++
	}
	data.CandidatesMore = data.CandidatesMore || page.Matching > len(page.Users)
	return nil
}

// handleSetNamedPolicySetting sets a setting on a named policy, or leaves
// it to the policies after it when the value is empty.
func (h *Handler) handleSetNamedPolicySetting(w http.ResponseWriter, r *http.Request) {
	setting, ok := adminNamedPolicySettingFor(r.PathValue("key"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	if _, list := adminPolicyLists[setting.Key]; list {
		h.changeAdminPolicyList(w, r, actor, r.PathValue("policyID"), setting)
		return
	}
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(ctx, "server.error.invalid_form"), http.StatusBadRequest)
		return
	}
	version, _ := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	policyID := r.PathValue("policyID")
	changes := adminChoiceChanges(setting, strings.TrimSpace(r.PostFormValue("value")), r.PostFormValue("locked") == "1")
	if _, options := adminOptionSettings[setting.Key]; options {
		var refused bool
		if changes, refused = h.adminNamedOptionsChanges(w, r, actor, policyID, setting); refused {
			return
		}
	}
	if _, err := h.adminService().SetPolicyValues(ctx, actor, policyID, version, changes, adminTwoFactorChoice(r), adminSignInMethodsChoice(r), adminPolicyImpactChoice(r)); err != nil {
		if confirm := adminPolicyImpactConfirmation(ctx, r, err); confirm != nil {
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), impact: confirm})
			return
		}
		if confirm := adminSignInMethodsConfirmation(ctx, r, err); confirm != nil {
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), signIn: confirm})
			return
		}
		if confirm := adminTwoFactorConfirmation(ctx, r, err); confirm != nil {
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), twoFactor: confirm})
			return
		}
		status, message := adminPolicyRefusal(ctx, err, "changing a setting of")
		extras := adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), status: status, pageError: message}
		// A setting changed in its row has no dialog to show again.
		if !adminNamedRowChoice(setting) && (admin.CodeOf(err) == admin.CodeVerificationRequired || admin.CodeOf(err) == admin.CodeInvalid) {
			extras.setting = setting.Key
		}
		h.renderNamedPolicy(w, r, extras)
		return
	}
	h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.policies.setting_saved", "setting", i18n.T(ctx, setting.Label)))
	redirectAdmin(w, r, views.AdminPolicyPath(policyID, adminPolicyTabOf(setting)))
}

func (h *Handler) handleChangeAdminPolicyAssignments(assign bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := h.adminActor(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		if err := r.ParseForm(); err != nil {
			http.Error(w, i18n.T(ctx, "server.error.invalid_form"), http.StatusBadRequest)
			return
		}
		policyID := r.PathValue("policyID")
		targets := adminPolicyTargetsFrom(r.PostForm["target"])
		service := h.adminService()
		var change *auth.PolicyAssignmentChange
		var err error
		if assign {
			change, err = service.AssignPolicy(ctx, actor, policyID, targets, adminTwoFactorChoice(r), adminSignInMethodsChoice(r), adminPolicyImpactChoice(r))
		} else {
			change, err = service.UnassignPolicy(ctx, actor, policyID, targets, adminSignInMethodsChoice(r), adminPolicyImpactChoice(r))
		}
		if confirm := adminPolicyImpactConfirmation(ctx, r, err); confirm != nil {
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: views.AdminNamedPolicyTabAssigned, impact: confirm})
			return
		}
		if confirm := adminSignInMethodsConfirmation(ctx, r, err); confirm != nil {
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: views.AdminNamedPolicyTabAssigned, signIn: confirm})
			return
		}
		if confirm := adminTwoFactorConfirmation(ctx, r, err); confirm != nil {
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: views.AdminNamedPolicyTabAssigned, twoFactor: confirm})
			return
		}
		if err != nil {
			status, message := adminPolicyRefusal(ctx, err, "changing who has")
			if admin.CodeOf(err) == admin.CodeInvalid && len(targets) == 0 {
				message = i18n.T(ctx, "admin.groups.error.nobody")
			}
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{
				tab: views.AdminNamedPolicyTabAssigned, status: status, pageError: message,
				assignOpen: assign && admin.CodeOf(err) != admin.CodeForbidden,
			})
			return
		}
		h.setAdminFlashSuccess(w, adminPolicyAssignmentMessage(ctx, assign, change))
		redirectAdmin(w, r, views.AdminPolicyPath(policyID, views.AdminNamedPolicyTabAssigned))
	}
}

// adminPolicyAssignmentMessage says who a change to a policy's
// assignments affected, naming one and counting more.
func adminPolicyAssignmentMessage(ctx context.Context, assign bool, change *auth.PolicyAssignmentChange) string {
	key := "admin.policies.unassigned"
	if assign {
		key = "admin.policies.assigned"
	}
	switch len(change.Changed) {
	case 0:
		return i18n.T(ctx, "admin.policies.unchanged")
	case 1:
		return i18n.T(ctx, key+"_one", "name", change.Changed[0].Name, "policy", change.Policy.Name)
	}
	return i18n.N(ctx, key, len(change.Changed), "count", i18n.Number(ctx, len(change.Changed)), "policy", change.Policy.Name)
}

func (h *Handler) handleUpdateAdminPolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	policyID := r.PathValue("policyID")
	form := views.AdminGroupForm{Name: r.PostFormValue("name"), Description: r.PostFormValue("description")}
	version, _ := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	updated, err := h.adminService().UpdatePolicy(ctx, actor, policyID, version, form.Name, form.Description)
	if err == nil {
		h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.policies.saved", "policy", updated.Name))
		redirectAdmin(w, r, views.AdminPolicyPath(policyID, views.AdminNamedPolicyTabDetails))
		return
	}
	extras := adminNamedPolicyExtras{tab: views.AdminNamedPolicyTabDetails, status: http.StatusBadRequest, details: &form}
	if !adminPolicyFormError(ctx, err, &form) {
		extras.status, extras.pageError = adminPolicyRefusal(ctx, err, "changing")
		if admin.CodeOf(err) == admin.CodeStale {
			extras.details = nil
		}
	}
	h.renderNamedPolicy(w, r, extras)
}

func (h *Handler) handleDeleteAdminPolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	policyID := r.PathValue("policyID")
	service := h.adminService()
	name := ""
	if detail, err := service.Policy(ctx, actor, policyID); err == nil {
		name = detail.Policy.Name
	}
	version, _ := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	if err := service.DeletePolicy(ctx, actor, policyID, version, adminSignInMethodsChoice(r), adminPolicyImpactChoice(r)); err != nil {
		if confirm := adminPolicyImpactConfirmation(ctx, r, err); confirm != nil {
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: views.AdminNamedPolicyTabDetails, impact: confirm})
			return
		}
		if confirm := adminSignInMethodsConfirmation(ctx, r, err); confirm != nil {
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: views.AdminNamedPolicyTabDetails, signIn: confirm})
			return
		}
		status, message := adminPolicyRefusal(ctx, err, "deleting")
		h.renderNamedPolicy(w, r, adminNamedPolicyExtras{
			tab: views.AdminNamedPolicyTabDetails, status: status, pageError: message,
			deleteOpen: admin.CodeOf(err) == admin.CodeVerificationRequired,
		})
		return
	}
	h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.policies.deleted", "policy", name))
	redirectAdmin(w, r, views.AdminPoliciesPath)
}
