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
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// A policy chooses the ways people can sign in (policy.SignInMethods)
// among the ways this server offers. The ways it doesn't offer aren't
// shown, and a change keeps what the policy stored for them, so taking a
// provider away and setting it up again brings back what was chosen. A
// policy that stored nothing allows them only when every way offered is
// checked: "every way" then includes the ones set up later, and "only
// these ways" doesn't grow when one is.

// adminSignInWay is a way to sign in the server offers: its name in
// policies, and what people call it.
type adminSignInWay struct {
	value, label string
}

// adminSignInWays are the ways to sign in this server offers, in the order
// the console lists them.
func (h *Handler) adminSignInWays(ctx context.Context) []adminSignInWay {
	ways := []adminSignInWay{
		{policy.SignInPassword, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodPassword, "")},
		{policy.SignInPasskey, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodPasskey, "")},
	}
	if h.auth.HasGoogleLogin() {
		ways = append(ways, adminSignInWay{policy.SignInGoogle, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodFederatedGoogle, "")})
	}
	if h.auth.HasMicrosoftLogin() {
		ways = append(ways, adminSignInWay{policy.SignInMicrosoft, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodFederatedMicrosoft, "")})
	}
	if h.auth.HasOIDCLogin() {
		ways = append(ways, adminSignInWay{policy.SignInOIDC, securitySessionAuthenticationLabel(ctx, auth.AuthenticationMethodFederatedOIDC, h.auth.OIDCLoginName())})
	}
	return ways
}

// adminSignInMethodsText is allowed in words: every way, when it allows
// even the ones the server doesn't offer, or else the ways the server
// offers that it allows.
func adminSignInMethodsText(ctx context.Context, ways []adminSignInWay, allowed []string) string {
	every := true
	for _, option := range policy.SignInMethods.Options {
		every = every && slices.Contains(allowed, option)
	}
	if every {
		return i18n.T(ctx, "admin.sign_in_methods.every")
	}
	var names []string
	for _, way := range ways {
		if slices.Contains(allowed, way.value) {
			names = append(names, way.label)
		}
	}
	if len(names) == 0 {
		return i18n.T(ctx, "admin.sign_in_methods.none")
	}
	return strings.Join(names, ", ")
}

// adminSignInMethodChoices are a dialog's checkboxes: each way the server
// offers, checked when allowed is.
func adminSignInMethodChoices(ways []adminSignInWay, allowed []string) []views.AdminSignInMethod {
	choices := make([]views.AdminSignInMethod, 0, len(ways))
	for _, way := range ways {
		choices = append(choices, views.AdminSignInMethod{Value: way.value, Label: way.label, Checked: slices.Contains(allowed, way.value)})
	}
	return choices
}

// adminSignInMethodsChosen reads the ways a dialog chose for a policy with
// values, adding the ways the server doesn't offer as the policy stores
// them; when it stores none, they're added only if every way offered was
// chosen. ok is false when it chose none the server offers.
func adminSignInMethodsChosen(r *http.Request, ways []adminSignInWay, values []policy.Value) (chosen []string, ok bool) {
	offered := map[string]bool{}
	for _, way := range ways {
		offered[way.value] = true
	}
	for _, value := range r.PostForm["method"] {
		if offered[value] && !slices.Contains(chosen, value) {
			chosen = append(chosen, value)
		}
	}
	if len(chosen) == 0 {
		return nil, false
	}
	kept, set := adminStoredSignInMethods(values)
	if !set && len(chosen) < len(ways) {
		kept = nil
	}
	for _, option := range policy.SignInMethods.Options {
		if !offered[option] && slices.Contains(kept, option) {
			chosen = append(chosen, option)
		}
	}
	return chosen, true
}

// adminStoredSignInMethods are the ways a policy's values allow, and
// whether it sets them; a policy that doesn't allows every way.
func adminStoredSignInMethods(values []policy.Value) ([]string, bool) {
	if stored, set := adminPolicyStoredList(policy.SignInMethods, values); set && stored != nil {
		return stored, true
	}
	return slices.Clone(policy.SignInMethods.Options), false
}

// adminCantSignInNote is the row's note: how many people can't sign in
// because of the policy, leading to them on the Users page.
func adminCantSignInNote(ctx context.Context, row *views.AdminPolicySetting, count int) {
	if count == 0 {
		return
	}
	row.Note = i18n.N(ctx, "admin.sign_in_methods.cant_sign_in", count, "count", i18n.Number(ctx, count))
	row.NoteHref = views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionCantSignIn)}.Path(1)
}

// setDefaultPolicySignInMethods sets the ways the Default policy allows.
// A change that takes one from people who use it asks first.
func (h *Handler) setDefaultPolicySignInMethods(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	ctx := r.Context()
	setting := policy.SignInMethods
	if err := r.ParseForm(); err != nil {
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, i18n.T(ctx, "auth.admin.form_invalid"), false, nil)
		return
	}
	detail, err := h.adminService().Policy(ctx, actor, policy.DefaultID)
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	ways := h.adminSignInWays(ctx)
	chosen, ok := adminSignInMethodsChosen(r, ways, detail.Values)
	if !ok {
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusBadRequest, "", false, func(dialog *views.AdminPolicySettingDialog) {
			dialog.Methods = adminSignInMethodChoices(ways, nil)
			dialog.MethodsError = i18n.T(ctx, "admin.sign_in_methods.choose_one")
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
		adminTwoFactorChoice(r), adminSignInMethodsChoice(r))
	if err == nil {
		h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.policies.setting_saved", "setting", i18n.T(ctx, setting.Label)))
		redirectAdmin(w, r, views.AdminDefaultPolicyTabPath(adminPolicyTabOf(setting)))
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
		log.Printf("set the Default policy's sign-in methods: %v", err)
		h.refuseDefaultPolicyChange(w, r, actor, setting, http.StatusInternalServerError, i18n.T(ctx, "admin.groups.error.failed"), false, nil)
	}
}

// adminNamedSignInMethodsRow puts a named policy's sign-in methods in
// words on its row, with how many people can't sign in because of it.
func (h *Handler) adminNamedSignInMethodsRow(ctx context.Context, actor admin.Actor, policyID string, values []policy.Value, row *views.AdminPolicySetting) error {
	if allowed, set := adminStoredSignInMethods(values); set {
		row.Value = adminSignInMethodsText(ctx, h.adminSignInWays(ctx), allowed)
	}
	counts, err := h.auth.CantSignInByPolicy(ctx, actor.UserID)
	if err != nil {
		return err
	}
	adminCantSignInNote(ctx, row, counts[policyID])
	return nil
}

// adminNamedSignInMethodsChanges reads what a named policy's sign-in
// methods dialog chose: leaving them to the policies after it, or only the
// ways checked. A choice of no way shows the dialog again, saying so, and
// refused is true.
func (h *Handler) adminNamedSignInMethodsChanges(w http.ResponseWriter, r *http.Request, actor admin.Actor, policyID string) (changes []policy.ValueChange, refused bool) {
	ctx := r.Context()
	setting := policy.SignInMethods
	if r.PostFormValue("value") == "" {
		return []policy.ValueChange{{Key: setting.Key}}, false
	}
	detail, err := h.adminService().Policy(ctx, actor, policyID)
	if err != nil {
		status, message := adminPolicyRefusal(ctx, err, "changing a setting of")
		h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), status: status, pageError: message})
		return nil, true
	}
	chosen, ok := adminSignInMethodsChosen(r, h.adminSignInWays(ctx), detail.Values)
	if !ok {
		h.renderNamedPolicy(w, r, adminNamedPolicyExtras{
			tab: adminPolicyTabOf(setting), status: http.StatusBadRequest, setting: setting.Key,
			methods: []string{}, methodsError: i18n.T(ctx, "admin.sign_in_methods.choose_one"),
		})
		return nil, true
	}
	raw, err := setting.Encode(chosen)
	if err != nil {
		log.Printf("encode a policy's sign-in methods: %v", err)
		h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), status: http.StatusInternalServerError, pageError: i18n.T(ctx, "admin.groups.error.failed")})
		return nil, true
	}
	return []policy.ValueChange{{Key: setting.Key, JSON: json.RawMessage(raw)}}, false
}
