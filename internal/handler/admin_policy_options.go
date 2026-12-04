package handler

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// Some settings are a choice of one or more options (policy.Subset): the
// ways people can sign in, and the types of account they can have. The
// console shows a checkbox for each option it offers. The ones it doesn't,
// such as a way to sign in the server hasn't set up, aren't shown, and a
// change keeps what the policy stored for them, so setting one up again
// brings back what was chosen. A policy that stored nothing allows them
// only when every option offered is checked: "every" then includes the
// ones offered later, and "only these" doesn't grow when one is.

// adminOption is an option the console offers: its name in policies, and
// what people call it.
type adminOption struct {
	value, label string
}

// adminOptionSetting is how the console shows a setting of options.
type adminOptionSetting struct {
	// offered are the options shown, in the order they're listed.
	offered func(h *Handler, ctx context.Context) []adminOption
	// The keys of its texts: the value when every option is allowed, and
	// when none the console offers is; a named policy's "only these" choice
	// and its detail; the refusal of a choice of none; and the note under
	// the checkboxes, if there's one.
	every, none, only, onlyDetail, chooseOne, note string
}

// adminOptionSettings are the settings chosen with checkboxes.
var adminOptionSettings = map[string]adminOptionSetting{
	policy.SignInMethods.Key: {
		offered: (*Handler).adminSignInWays,
		every:   "admin.sign_in_methods.every", none: "admin.sign_in_methods.none",
		only: "admin.sign_in_methods.only", onlyDetail: "admin.sign_in_methods.only_detail",
		chooseOne: "admin.sign_in_methods.choose_one", note: "admin.sign_in_methods.offered",
	},
	policy.MailAccountTypes.Key: {
		offered: func(_ *Handler, ctx context.Context) []adminOption { return adminAccountTypes(ctx) },
		every:   "admin.account_types.every", none: "admin.account_types.every",
		only: "admin.account_types.only", onlyDetail: "admin.account_types.only_detail",
		chooseOne: "admin.account_types.choose_one",
	},
	policy.TranslationProviders.Key: {
		offered: func(_ *Handler, ctx context.Context) []adminOption { return adminTranslationProviders(ctx) },
		every:   "admin.translation_providers.every", none: "admin.translation_providers.none",
		only: "admin.translation_providers.only", onlyDetail: "admin.translation_providers.only_detail",
	},
}

// adminTranslationProviders are the translation services a policy can
// allow, named as people see them in Settings.
func adminTranslationProviders(ctx context.Context) []adminOption {
	services := make([]adminOption, 0, len(policy.TranslationProviders.Options))
	for _, option := range policy.TranslationProviders.Options {
		services = append(services, adminOption{option, translationProviderLabel(ctx, option)})
	}
	return services
}

// adminAccountTypes are the types of account a policy can allow, all of
// them always offered.
func adminAccountTypes(ctx context.Context) []adminOption {
	types := make([]adminOption, 0, len(policy.MailAccountTypes.Options))
	for _, option := range policy.MailAccountTypes.Options {
		types = append(types, adminOption{option, i18n.T(ctx, "admin.account_types."+option)})
	}
	return types
}

// adminOptionsText is allowed in words: every option, when it allows even
// the ones the console doesn't offer, or else the options it offers that
// it allows.
func adminOptionsText(ctx context.Context, setting *policy.Setting, offered []adminOption, allowed []string) string {
	texts := adminOptionSettings[setting.Key]
	every := true
	for _, option := range setting.Options {
		every = every && slices.Contains(allowed, option)
	}
	if every {
		return i18n.T(ctx, texts.every)
	}
	var names []string
	for _, option := range offered {
		if slices.Contains(allowed, option.value) {
			names = append(names, option.label)
		}
	}
	if len(names) == 0 {
		return i18n.T(ctx, texts.none)
	}
	return strings.Join(names, ", ")
}

// adminOptionViews are a dialog's checkboxes: each option offered, checked
// when allowed is.
func adminOptionViews(offered []adminOption, allowed []string) []views.AdminPolicyOption {
	choices := make([]views.AdminPolicyOption, 0, len(offered))
	for _, option := range offered {
		choices = append(choices, views.AdminPolicyOption{Value: option.value, Label: option.label, Checked: slices.Contains(allowed, option.value)})
	}
	return choices
}

// adminOptionsChosen reads the options a dialog chose for a policy with
// values, adding the ones the console doesn't offer as the policy stores
// them; when it stores none, they're added only if every option offered
// was chosen. ok is false when it chose none of those offered, unless the
// setting allows none.
func adminOptionsChosen(r *http.Request, setting *policy.Setting, offered []adminOption, values []policy.Value) (chosen []string, ok bool) {
	shown := map[string]bool{}
	for _, option := range offered {
		shown[option.value] = true
	}
	for _, value := range r.PostForm["option"] {
		if shown[value] && !slices.Contains(chosen, value) {
			chosen = append(chosen, value)
		}
	}
	if len(chosen) == 0 && !setting.NoneAllowed {
		return nil, false
	}
	kept, set := adminStoredOptions(setting, values)
	if !set && len(chosen) < len(offered) {
		kept = nil
	}
	if chosen == nil {
		chosen = []string{}
	}
	for _, option := range setting.Options {
		if !shown[option] && slices.Contains(kept, option) {
			chosen = append(chosen, option)
		}
	}
	return chosen, true
}

// adminStoredOptions are the options a policy's values allow for setting,
// and whether it sets them; a policy that doesn't allows every option.
func adminStoredOptions(setting *policy.Setting, values []policy.Value) ([]string, bool) {
	if stored, set := adminPolicyStoredList(setting, values); set && stored != nil {
		return stored, true
	}
	return slices.Clone(setting.Options), false
}

// adminOptionsDialog fills a Default policy dialog's checkboxes for
// setting, with allowed checked.
func (h *Handler) adminOptionsDialog(ctx context.Context, dialog *views.AdminPolicySettingDialog, setting *policy.Setting, allowed []string) {
	texts := adminOptionSettings[setting.Key]
	dialog.Options = adminOptionViews(texts.offered(h, ctx), allowed)
	if texts.note != "" {
		dialog.OptionsNote = i18n.T(ctx, texts.note)
	}
}

// adminNamedOptionsDialog fills a named policy dialog's checkboxes for
// setting, with allowed checked, and why the last choice was refused.
func (h *Handler) adminNamedOptionsDialog(ctx context.Context, dialog *views.AdminNamedPolicySettingDialog, setting *policy.Setting, allowed []string, problem string) {
	texts := adminOptionSettings[setting.Key]
	dialog.Options, dialog.OptionsError = adminOptionViews(texts.offered(h, ctx), allowed), problem
	dialog.OnlyLabel, dialog.OnlyDetail = i18n.T(ctx, texts.only), i18n.T(ctx, texts.onlyDetail)
	if texts.note != "" {
		dialog.OptionsNote = i18n.T(ctx, texts.note)
	}
}

// setDefaultPolicyOptions sets the options the Default policy allows for
// setting. A change that takes a way to sign in from people who use it
// asks first.
func (h *Handler) setDefaultPolicyOptions(w http.ResponseWriter, r *http.Request, actor admin.Actor, setting *policy.Setting) {
	ctx := r.Context()
	texts := adminOptionSettings[setting.Key]
	if err := r.ParseForm(); err != nil {
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, i18n.T(ctx, "auth.admin.form_invalid"), false, nil)
		return
	}
	detail, err := h.adminService().Policy(ctx, actor, policy.DefaultID)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	offered := texts.offered(h, ctx)
	chosen, ok := adminOptionsChosen(r, setting, offered, detail.Values)
	if !ok {
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, "", false, func(dialog *views.AdminPolicySettingDialog) {
			dialog.Options = adminOptionViews(offered, nil)
			dialog.OptionsError = i18n.T(ctx, texts.chooseOne)
		})
		return
	}
	raw, err := setting.Encode(chosen)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	version, _ := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	_, err = h.adminService().SetPolicyValues(ctx, actor, policy.DefaultID, version, []policy.ValueChange{{Key: setting.Key, JSON: json.RawMessage(raw)}},
		adminTwoFactorChoice(r), adminSignInMethodsChoice(r), adminPolicyImpactChoice(r))
	h.finishDefaultPolicyChange(w, r, actor, setting, err)
}

// finishDefaultPolicyChange answers a change to one of the Default
// policy's settings: back to its tab when it was made, or what to confirm
// first, or the setting's dialog with why it wasn't.
func (h *Handler) finishDefaultPolicyChange(w http.ResponseWriter, r *http.Request, actor admin.Actor, setting *policy.Setting, err error) {
	ctx := r.Context()
	if err == nil {
		h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.policies.setting_saved", "setting", i18n.T(ctx, setting.Label)))
		redirectAdmin(w, r, views.AdminDefaultPolicyTabPath(adminPolicyTabOf(setting)))
		return
	}
	if confirm := adminPolicyImpactConfirmation(ctx, r, err); confirm != nil {
		h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{impact: confirm})
		return
	}
	if confirm := adminSignInMethodsConfirmation(ctx, r, err); confirm != nil {
		h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{signIn: confirm})
		return
	}
	if confirm := adminTwoFactorConfirmation(ctx, r, err); confirm != nil {
		h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{twoFactor: confirm})
		return
	}
	switch admin.CodeOf(err) {
	case admin.CodeForbidden:
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
	case admin.CodeVerificationRequired:
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusForbidden, i18n.T(ctx, "admin.policies.verify"), true, nil)
	case admin.CodeStale:
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusConflict, i18n.T(ctx, "admin.policies.error.stale"), false, nil)
	default:
		log.Printf("set the Default policy's %s: %v", setting.Key, err)
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusInternalServerError, i18n.T(ctx, "admin.groups.error.failed"), false, nil)
	}
}

// adminNamedOptionsChanges reads what a named policy's dialog chose for
// setting: leaving it to the policies after it, or only the options
// checked. A choice of none shows the dialog again, saying so, and refused
// is true.
func (h *Handler) adminNamedOptionsChanges(w http.ResponseWriter, r *http.Request, actor admin.Actor, policyID string, setting *policy.Setting) (changes []policy.ValueChange, refused bool) {
	ctx := r.Context()
	texts := adminOptionSettings[setting.Key]
	if r.PostFormValue("value") == "" {
		return []policy.ValueChange{{Key: setting.Key}}, false
	}
	detail, err := h.adminService().Policy(ctx, actor, policyID)
	if err != nil {
		status, message := adminPolicyRefusal(ctx, err, "changing a setting of")
		h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), status: status, pageError: message})
		return nil, true
	}
	chosen, ok := adminOptionsChosen(r, setting, texts.offered(h, ctx), detail.Values)
	if !ok {
		h.renderNamedPolicy(w, r, adminNamedPolicyExtras{
			tab: adminPolicyTabOf(setting), status: http.StatusBadRequest, setting: setting.Key,
			options: []string{}, optionsError: i18n.T(ctx, texts.chooseOne),
		})
		return nil, true
	}
	raw, err := setting.Encode(chosen)
	if err != nil {
		log.Printf("encode a policy's %s: %v", setting.Key, err)
		h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), status: http.StatusInternalServerError, pageError: i18n.T(ctx, "admin.groups.error.failed")})
		return nil, true
	}
	return []policy.ValueChange{{Key: setting.Key, JSON: json.RawMessage(raw)}}, false
}
