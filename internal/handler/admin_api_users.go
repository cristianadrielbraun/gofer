package handler

import (
	"net/http"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// adminAPIUser is a person as the API shows them in a list.
type adminAPIUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	// Status is "pending", "active" or "disabled".
	Status string `json:"status"`
	// Kind is "user" for someone who uses Gofer for mail, or
	// "administrator".
	Kind       string              `json:"kind"`
	CreatedAt  time.Time           `json:"created_at"`
	LastSignIn *time.Time          `json:"last_sign_in_at"`
	CantSignIn bool                `json:"cant_sign_in"`
	Deleting   bool                `json:"deleting"`
	Password   adminAPIPassword    `json:"password"`
	TwoStep    adminAPITwoStep     `json:"two_step"`
	Invitation *adminAPIInvitation `json:"invitation"`
}

type adminAPIPassword struct {
	Set              bool       `json:"set"`
	ChangeRequired   bool       `json:"change_required"`
	ResetRequestedAt *time.Time `json:"reset_requested_at"`
}

// adminAPITwoStep is whether two-step sign-in is required of someone and
// whether they've set it up.
type adminAPITwoStep struct {
	Required bool `json:"required"`
	// PasskeyCounts: a passkey on its own meets the requirement.
	PasskeyCounts bool `json:"passkey_counts"`
	SetUp         bool `json:"set_up"`
}

type adminAPIInvitation struct {
	// State is "active", "expired" or "revoked" for an invitation link, or
	// "mail" for someone who joins by signing in with their mail account,
	// which doesn't expire.
	State     string     `json:"state"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// adminAPIUserDetail is one person, with how they sign in.
type adminAPIUserDetail struct {
	adminAPIUser
	DisabledAt        *time.Time              `json:"disabled_at"`
	Passkeys          int                     `json:"passkeys"`
	AuthenticatorApp  bool                    `json:"authenticator_app"`
	RecoveryCodesLeft int                     `json:"recovery_codes_left"`
	LinkedAccounts    []adminAPILinkedAccount `json:"linked_accounts"`
	Sessions          int                     `json:"sessions"`
}

type adminAPILinkedAccount struct {
	Provider   string     `json:"provider"`
	Email      string     `json:"email"`
	LinkedAt   time.Time  `json:"linked_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

func adminAPIUserFrom(person auth.AdministratorUserSummary) adminAPIUser {
	user := adminAPIUser{
		ID: person.ID, Username: person.Username, Status: string(person.Status), Kind: "user",
		CreatedAt: person.CreatedAt, LastSignIn: person.LastLoginAt, CantSignIn: person.CantSignIn, Deleting: person.DeletionPending,
		Password: adminAPIPassword{Set: person.HasPassword, ChangeRequired: person.PasswordChangeRequired, ResetRequestedAt: person.PasswordResetRequestedAt},
		TwoStep: adminAPITwoStep{
			Required:      person.MFARequired || person.PolicyMFARequired,
			PasskeyCounts: (person.MFARequired && person.MFAPasskeyCounts) || (person.PolicyMFARequired && person.PolicyMFAPasskeyCounts),
			SetUp:         person.HasSecondFactor,
		},
	}
	if person.UserType == auth.UserTypeManagement {
		user.Kind = "administrator"
	}
	if person.InvitationState != "" && person.InvitationState != auth.AdministratorUserInvitationNotIssued {
		user.Invitation = &adminAPIInvitation{State: string(person.InvitationState), ExpiresAt: person.InvitationExpiresAt}
	}
	return user
}

func (h *Handler) handleAPIUsers(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	locale := i18n.FromRequest(r)
	fields := map[string]string{}
	page := adminAPIPageFrom(r, fields)
	query := auth.AdministratorUserQuery{
		Webmail: true, Offset: page.Offset, Limit: page.Limit,
		Search: strings.TrimSpace(r.URL.Query().Get("search")),
		Group:  strings.TrimSpace(r.URL.Query().Get("group")),
	}
	switch status := auth.UserStatus(r.URL.Query().Get("status")); status {
	case "", auth.UserStatusPending, auth.UserStatusActive, auth.UserStatusDisabled:
		query.Status = status
	default:
		fields["status"] = i18n.Translate(locale, "admin.api.field.status")
	}
	if len(fields) > 0 {
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), fields)
		return
	}
	people, err := h.adminService().People(r.Context(), actor, query)
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPIChange{doing: "list people"}, err)
		return
	}
	list := adminAPIList[adminAPIUser]{Data: make([]adminAPIUser, 0, len(people.Users)), Matching: people.Matching}
	for _, person := range people.Users {
		list.Data = append(list.Data, adminAPIUserFrom(person))
	}
	// A short page is the last even if the count says otherwise, so a
	// script can't loop on empty pages if people leave while it reads.
	if next := page.Offset + len(people.Users); len(people.Users) == page.Limit && next < people.Matching {
		list.NextCursor = adminAPICursor(next)
	}
	writeAdminAPIJSON(w, http.StatusOK, list)
}

func (h *Handler) handleAPIUser(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	person, err := h.adminService().Person(r.Context(), actor, r.PathValue("id"))
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPIChange{doing: "read a person"}, err)
		return
	}
	writeAdminAPIJSON(w, http.StatusOK, map[string]any{"data": adminAPIUserDetailFrom(person)})
}

func adminAPIUserDetailFrom(person *auth.AdministratorUserDetail) adminAPIUserDetail {
	detail := adminAPIUserDetail{
		adminAPIUser: adminAPIUserFrom(person.AdministratorUserSummary),
		DisabledAt:   person.DisabledAt, Passkeys: person.Passkeys, AuthenticatorApp: person.AuthenticatorAppSince != nil,
		RecoveryCodesLeft: person.RecoveryCodesLeft, Sessions: person.WorkingSessions,
		LinkedAccounts: make([]adminAPILinkedAccount, 0, len(person.Identities)),
	}
	for _, identity := range person.Identities {
		detail.LinkedAccounts = append(detail.LinkedAccounts, adminAPILinkedAccount{
			Provider: identity.Provider, Email: identity.Email, LinkedAt: identity.LinkedAt, LastUsedAt: identity.LastUsedAt,
		})
	}
	return detail
}
