package handler

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// Groups through the admin API. Changes name the version of the group
// they were made from, so a script doesn't undo someone else's rename.
//
// A change that a group's policies carry to its people can take things
// from them: a way to sign in, other settings, or sign-in without
// two-step. Such a change is refused with what it would do, in details,
// and goes through when it's sent again accepting it (accept: "two_step",
// "sign_in_methods", "policy_impact"), as the console asks before making
// it.

// adminAPIGroup is a group as the API shows it.
type adminAPIGroup struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Members is how many people are in it.
	Members int `json:"members"`
	// Version goes up with each rename or new description; changes send
	// the version they were made from.
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// adminAPIGroupDetail is a group with who is in it.
type adminAPIGroupDetail struct {
	adminAPIGroup
	People []adminAPIGroupMember `json:"people"`
}

type adminAPIGroupMember struct {
	ID       string    `json:"id"`
	Username string    `json:"username"`
	Name     string    `json:"name"`
	Status   string    `json:"status"`
	AddedAt  time.Time `json:"added_at"`
}

func adminAPIGroupFrom(group directory.Group) adminAPIGroup {
	return adminAPIGroup{
		ID: group.ID, Name: group.Name, Description: group.Description, Members: group.MemberCount,
		Version: group.Version, CreatedAt: group.CreatedAt, UpdatedAt: group.UpdatedAt,
	}
}

func adminAPIGroupDetailFrom(detail *auth.GroupDetail) adminAPIGroupDetail {
	group := adminAPIGroupDetail{adminAPIGroup: adminAPIGroupFrom(detail.Group), People: make([]adminAPIGroupMember, 0, len(detail.Members))}
	for _, member := range detail.Members {
		group.People = append(group.People, adminAPIGroupMember{
			ID: member.UserID, Username: member.Username, Name: member.Name, Status: string(member.Status), AddedAt: member.AddedAt,
		})
	}
	return group
}

var (
	adminAPIGroupChange   = adminAPIChange{doing: "change a group"}
	adminAPIGroupDeletion = adminAPIChange{doing: "delete a group", messages: map[admin.Code]string{
		admin.CodeUnavailable: "admin.api.refused.group_in_use",
	}}
	adminAPIGroupMembersChange = adminAPIChange{doing: "change a group's members", messages: map[admin.Code]string{
		admin.CodeUnavailable: "admin.api.refused.group_member",
	}}
)

func (h *Handler) handleAPIGroups(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	fields := map[string]string{}
	page := adminAPIPageFrom(r, fields)
	if len(fields) > 0 {
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), fields)
		return
	}
	groups, err := h.adminService().ListGroups(r.Context(), actor)
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPIChange{doing: "list groups"}, err)
		return
	}
	list := adminAPIList[adminAPIGroup]{Data: []adminAPIGroup{}, Matching: len(groups)}
	for _, group := range groups[min(page.Offset, len(groups)):min(page.Offset+page.Limit, len(groups))] {
		list.Data = append(list.Data, adminAPIGroupFrom(group))
	}
	if next := page.Offset + page.Limit; next < len(groups) {
		list.NextCursor = adminAPICursor(next)
	}
	writeAdminAPIJSON(w, http.StatusOK, list)
}

// adminAPIGroupNamed is the group the request's {id} names, as the
// service account sees it, or false once the request has been answered.
func (h *Handler) adminAPIGroupNamed(w http.ResponseWriter, r *http.Request, actor admin.Actor) (*auth.GroupDetail, bool) {
	group, err := h.adminService().Group(r.Context(), actor, r.PathValue("id"))
	if err != nil {
		// A group that's gone, or out of reach, isn't there.
		if admin.CodeOf(err) == admin.CodeUnavailable {
			writeAdminAPIError(w, r, http.StatusNotFound, string(admin.CodeNotFound), nil)
			return nil, false
		}
		writeAdminAPIRefusal(w, r, adminAPIChange{doing: "read a group"}, err)
		return nil, false
	}
	return group, true
}

func (h *Handler) handleAPIGroup(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	group, ok := h.adminAPIGroupNamed(w, r, actor)
	if !ok {
		return
	}
	writeAdminAPIJSON(w, http.StatusOK, map[string]any{"data": adminAPIGroupDetailFrom(group)})
}

// writeAdminAPIGroupFields refuses a group's name or description, and
// reports whether err was about one.
func writeAdminAPIGroupFields(w http.ResponseWriter, r *http.Request, err error) bool {
	field, key := "", ""
	switch {
	case errors.Is(err, directory.ErrNameTaken):
		field, key = "name", "admin.groups.error.name_taken"
	case errors.Is(err, directory.ErrNameInvalid):
		field, key = "name", "admin.groups.error.name_invalid"
	case errors.Is(err, directory.ErrDescriptionLong):
		field, key = "description", "admin.groups.error.description_invalid"
	default:
		return false
	}
	writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), map[string]string{
		field: i18n.Translate(i18n.FromRequest(r), key),
	})
	return true
}

type adminAPIGroupBody struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Version     *int64  `json:"version"`
}

func (h *Handler) handleAPICreateGroup(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	var body adminAPIGroupBody
	if !readAdminAPIBody(w, r, &body, false) {
		return
	}
	if body.Version != nil || body.Name == nil {
		fields := map[string]string{}
		if body.Name == nil {
			fields["name"] = i18n.Translate(i18n.FromRequest(r), "admin.api.field.required")
		}
		if body.Version != nil {
			fields["version"] = i18n.Translate(i18n.FromRequest(r), "admin.api.field.not_taken")
		}
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), fields)
		return
	}
	group, err := h.adminService().CreateGroup(r.Context(), actor, *body.Name, stringOr(body.Description, ""))
	if err != nil {
		if !writeAdminAPIGroupFields(w, r, err) {
			writeAdminAPIRefusal(w, r, adminAPIGroupChange, err)
		}
		return
	}
	w.Header().Set("Location", auth.AdminAPIPath+"/groups/"+group.ID)
	writeAdminAPIJSON(w, http.StatusCreated, map[string]any{"data": adminAPIGroupFrom(*group)})
}

// handleAPIUpdateGroup renames a group or changes its description; what
// the body leaves out stays as it is.
func (h *Handler) handleAPIUpdateGroup(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	var body adminAPIGroupBody
	if !readAdminAPIBody(w, r, &body, false) {
		return
	}
	if body.Version == nil {
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), map[string]string{
			"version": i18n.Translate(i18n.FromRequest(r), "admin.api.field.version"),
		})
		return
	}
	current, ok := h.adminAPIGroupNamed(w, r, actor)
	if !ok {
		return
	}
	group, err := h.adminService().UpdateGroup(r.Context(), actor, current.Group.ID, *body.Version,
		stringOr(body.Name, current.Group.Name), stringOr(body.Description, current.Group.Description))
	if err != nil {
		if !writeAdminAPIGroupFields(w, r, err) {
			writeAdminAPIRefusal(w, r, adminAPIGroupChange, err)
		}
		return
	}
	writeAdminAPIJSON(w, http.StatusOK, map[string]any{"data": adminAPIGroupFrom(*group)})
}

func stringOr(value *string, otherwise string) string {
	if value == nil {
		return otherwise
	}
	return *value
}

// adminAPIAccepted is what a change accepts doing to people, and whether
// to end the sessions that no longer meet what's required of them.
type adminAPIAccepted struct {
	twoFactor auth.TwoFactorChoice
	signIn    auth.SignInMethodsChoice
	impact    auth.PolicyImpactChoice
}

// The confirmations a change can wait for, as accept names them.
const (
	adminAPIAcceptTwoStep       = "two_step"
	adminAPIAcceptSignInMethods = "sign_in_methods"
	adminAPIAcceptPolicyImpact  = "policy_impact"
)

// adminAPIAcceptedFrom reads accept and sign_out, or says what's wrong
// with accept in fields.
func adminAPIAcceptedFrom(r *http.Request, accept []string, signOut bool, fields map[string]string) adminAPIAccepted {
	accepted := adminAPIAccepted{}
	for _, value := range accept {
		switch value {
		case adminAPIAcceptTwoStep:
			accepted.twoFactor = auth.TwoFactorChoice{Confirmed: true, SignOut: signOut}
		case adminAPIAcceptSignInMethods:
			accepted.signIn = auth.SignInMethodsChoice{Confirmed: true, SignOut: signOut}
		case adminAPIAcceptPolicyImpact:
			accepted.impact = auth.PolicyImpactChoice{Confirmed: true}
		default:
			fields["accept"] = i18n.Translate(i18n.FromRequest(r), "admin.api.field.accept")
		}
	}
	return accepted
}

// adminAPIPersonRef is someone an answer names.
type adminAPIPersonRef struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

func adminAPIPeopleRefs(people []auth.InstanceMFAPolicyPerson) []adminAPIPersonRef {
	refs := make([]adminAPIPersonRef, 0, len(people))
	for _, person := range people {
		refs = append(refs, adminAPIPersonRef{ID: person.ID, Username: person.Username})
	}
	return refs
}

// adminAPIPolicyLoss is one thing a change would take from people.
type adminAPIPolicyLoss struct {
	Setting  string                      `json:"setting"`
	What     string                      `json:"what"`
	Count    int                         `json:"count"`
	People   int                         `json:"people"`
	Examples []adminAPIPolicyLossExample `json:"examples"`
}

type adminAPIPolicyLossExample struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	Name     string `json:"name,omitempty"`
}

// writeAdminAPIConfirmation refuses a change waiting to be accepted, with
// what it would do, and reports whether err was one. bulk says it was a
// change to more people than one change takes, which can't be accepted
// as a whole.
func writeAdminAPIConfirmation(w http.ResponseWriter, r *http.Request, err error, bulk bool) bool {
	var code, key string
	var details any
	var twoFactor *auth.TwoFactorConfirmationError
	var signIn *auth.SignInMethodsConfirmationError
	var impact *admin.PolicyImpactError
	switch {
	case errors.As(err, &twoFactor):
		code, key = adminAPIAcceptTwoStep, "admin.api.confirm.two_step"
		details = map[string]any{
			"people": twoFactor.Preview.People, "without_app": adminAPIPeopleRefs(twoFactor.Preview.WithoutApp),
			"without_app_total": twoFactor.Preview.WithoutAppTotal, "sessions_to_end": twoFactor.Preview.SessionsToEnd,
		}
	case errors.As(err, &signIn):
		code, key = adminAPIAcceptSignInMethods, "admin.api.confirm.sign_in_methods"
		details = map[string]any{
			"people": signIn.Preview.People, "left_without_sign_in": adminAPIPeopleRefs(signIn.Preview.Blocked),
			"left_without_sign_in_total": signIn.Preview.BlockedTotal, "sessions_to_end": signIn.Preview.SessionsToEnd,
		}
	case errors.As(err, &impact):
		code, key = adminAPIAcceptPolicyImpact, "admin.api.confirm.policy_impact"
		losses := make([]adminAPIPolicyLoss, 0, len(impact.Losses))
		for _, loss := range impact.Losses {
			item := adminAPIPolicyLoss{Setting: loss.Setting, What: loss.What, Count: loss.Count, People: loss.People, Examples: []adminAPIPolicyLossExample{}}
			for _, example := range loss.Examples {
				item.Examples = append(item.Examples, adminAPIPolicyLossExample{UserID: example.UserID, Username: example.Username, Name: example.Name})
			}
			losses = append(losses, item)
		}
		details = map[string]any{"losses": losses}
	default:
		return false
	}
	if bulk {
		key = "admin.api.confirm.too_many"
	}
	writeAdminAPIErrorBody(w, r, http.StatusConflict, adminAPIErrorBody{Code: code, Message: i18n.Translate(i18n.FromRequest(r), key), Details: details})
	return true
}

// handleAPIDeleteGroup deletes a group, with ?version= the version it
// was read at, and ?accept= and ?sign_out=true when its policies would
// take something from its people.
func (h *Handler) handleAPIDeleteGroup(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	query := r.URL.Query()
	fields := map[string]string{}
	version, err := strconv.ParseInt(query.Get("version"), 10, 64)
	if err != nil {
		fields["version"] = i18n.Translate(i18n.FromRequest(r), "admin.api.field.version")
	}
	var accept []string
	if value := query.Get("accept"); value != "" {
		accept = strings.Split(value, ",")
	}
	signOut, err := adminAPIQueryBool(query.Get("sign_out"))
	if err != nil {
		fields["sign_out"] = i18n.Translate(i18n.FromRequest(r), "admin.api.field.boolean")
	}
	accepted := adminAPIAcceptedFrom(r, accept, signOut, fields)
	if len(fields) > 0 {
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), fields)
		return
	}
	group, ok := h.adminAPIGroupNamed(w, r, actor)
	if !ok {
		return
	}
	members, err := h.adminService().DeleteGroup(r.Context(), actor, group.Group.ID, version, accepted.signIn, accepted.impact)
	if err != nil {
		if !writeAdminAPIConfirmation(w, r, err, false) {
			writeAdminAPIRefusal(w, r, adminAPIGroupDeletion, err)
		}
		return
	}
	writeAdminAPIJSON(w, http.StatusOK, map[string]any{"deleted": map[string]any{"id": group.Group.ID, "name": group.Group.Name, "members": members}})
}

func adminAPIQueryBool(value string) (bool, error) {
	if value == "" {
		return false, nil
	}
	return strconv.ParseBool(value)
}

// adminAPIMembersBody is a change to who is in a group.
type adminAPIMembersBody struct {
	UserIDs []string `json:"user_ids"`
	Accept  []string `json:"accept"`
	// SignOut ends the sessions that no longer meet what the accepted
	// change requires of their people.
	SignOut bool `json:"sign_out"`
}

// handleAPIChangeGroupMembers adds people to a group, or removes them.
// Up to admin.MaxBulkPeople change at once; more change in a background
// job, which can't accept taking things from people for them all.
func (h *Handler) handleAPIChangeGroupMembers(add bool) func(http.ResponseWriter, *http.Request, admin.Actor) {
	return func(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
		var body adminAPIMembersBody
		if !readAdminAPIBody(w, r, &body, false) {
			return
		}
		fields := map[string]string{}
		var people []string
		for _, id := range body.UserIDs {
			if id = strings.TrimSpace(id); id != "" && !slices.Contains(people, id) {
				people = append(people, id)
			}
		}
		if len(people) == 0 {
			fields["user_ids"] = i18n.Translate(i18n.FromRequest(r), "admin.api.field.user_ids")
		}
		accepted := adminAPIAcceptedFrom(r, body.Accept, body.SignOut, fields)
		if len(fields) > 0 {
			writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), fields)
			return
		}
		group, ok := h.adminAPIGroupNamed(w, r, actor)
		if !ok {
			return
		}
		if len(people) > admin.MaxBulkPeople {
			h.startAPIGroupMembersJob(w, r, actor, add, group.Group.ID, people)
			return
		}
		service := h.adminService()
		var change *auth.GroupMembershipChange
		var err error
		if add {
			change, err = service.AddToGroup(r.Context(), actor, group.Group.ID, people, accepted.twoFactor, accepted.signIn, accepted.impact)
		} else {
			change, err = service.RemoveFromGroup(r.Context(), actor, group.Group.ID, people, accepted.signIn, accepted.impact)
		}
		if err != nil {
			if !writeAdminAPIConfirmation(w, r, err, false) {
				writeAdminAPIRefusal(w, r, adminAPIGroupMembersChange, err)
			}
			return
		}
		changed := make([]adminAPIPersonRef, 0, len(change.ChangedIDs))
		for i, id := range change.ChangedIDs {
			changed = append(changed, adminAPIPersonRef{ID: id, Username: change.Changed[i]})
		}
		writeAdminAPIJSON(w, http.StatusOK, map[string]any{"data": adminAPIGroupFrom(change.Group), "changed": changed})
	}
}

// startAPIGroupMembersJob changes the members of a group in a background
// job, as the console's change to many people does, once the whole
// change would be allowed. The job shows on the Jobs page, started by the
// service account.
func (h *Handler) startAPIGroupMembersJob(w http.ResponseWriter, r *http.Request, actor admin.Actor, add bool, groupID string, people []string) {
	action := admin.BulkRemoveFromGroup
	if add {
		action = admin.BulkAddToGroup
	}
	ctx := r.Context()
	longCtx, err := h.auth.VerifyLongChange(ctx, actor.UserID, "", action.Permission())
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPIGroupMembersChange, err)
		return
	}
	if _, err := h.adminService().TryBulkGroup(longCtx, actor, action, groupID, people); err != nil {
		if !writeAdminAPIConfirmation(w, r, err, true) {
			writeAdminAPIRefusal(w, r, adminAPIGroupMembersChange, err)
		}
		return
	}
	// The job outlives the request, keeping its values: the token it was
	// started with, which each batch checks again, and the language.
	jobCtx, cancel := context.WithCancel(context.WithoutCancel(longCtx))
	id, started := h.jobs.startBulk(string(action), actor.UserID, h.adminUsername(ctx, actor.UserID), len(people), cancel)
	if !started {
		cancel()
		writeAdminAPIError(w, r, http.StatusConflict, "job_running", nil)
		return
	}
	go h.runAdminUsersBulkJob(jobCtx, cancel, id, actor, action, groupID, people, "")
	writeAdminAPIJSON(w, http.StatusAccepted, map[string]any{"job": map[string]any{"id": id, "people": len(people)}})
}
