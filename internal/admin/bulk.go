package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// MaxBulkPeople is how many people one bulk change takes, until changes to
// more run as background jobs.
const MaxBulkPeople = 200

// BulkAction is a change made to many people at once.
type BulkAction string

const (
	BulkDisable               BulkAction = "disable"
	BulkEnable                BulkAction = "enable"
	BulkRequireMFA            BulkAction = "require-mfa"
	BulkClearMFA              BulkAction = "clear-mfa"
	BulkRequirePasswordChange BulkAction = "require-password-change"
	BulkSignOut               BulkAction = "sign-out"
	BulkAddToGroup            BulkAction = "add-to-group"
	BulkRemoveFromGroup       BulkAction = "remove-from-group"
)

// BulkActions are the bulk changes, in the order they're offered.
var BulkActions = []BulkAction{BulkDisable, BulkEnable, BulkRequireMFA, BulkClearMFA, BulkRequirePasswordChange, BulkSignOut, BulkAddToGroup, BulkRemoveFromGroup}

// ForGroup reports whether action changes who is in a group, which it
// names (BulkGroup).
func (action BulkAction) ForGroup() bool {
	return action == BulkAddToGroup || action == BulkRemoveFromGroup
}

// Valid reports whether action is one of BulkActions.
func (action BulkAction) Valid() bool {
	for _, known := range BulkActions {
		if action == known {
			return true
		}
	}
	return false
}

// Permission is what the administrator needs to make action.
func (action BulkAction) Permission() authz.Permission {
	switch action {
	case BulkRequireMFA, BulkClearMFA:
		return authz.UsersMFAPolicy
	case BulkRequirePasswordChange:
		return authz.UsersCredentials
	case BulkAddToGroup, BulkRemoveFromGroup:
		return authz.GroupsMembers
	default:
		return authz.UsersAccess
	}
}

// Reason says why a bulk change left someone out, or what went wrong with
// them. Failures use the Code of the error, such as "needs_authenticator".
type Reason string

const (
	// ReasonYou: the change isn't for the administrator making it.
	ReasonYou Reason = "you"
	// ReasonUnchanged: they already are as the change asks.
	ReasonUnchanged Reason = "unchanged"
	// ReasonPending: they haven't accepted their invitation yet.
	ReasonPending Reason = "pending"
	// ReasonDeleting: they're being deleted.
	ReasonDeleting Reason = "deleting"
	// ReasonAdministrator: the change isn't for administrators.
	ReasonAdministrator Reason = "administrator"
	// ReasonNoPassword: they sign in without a password.
	ReasonNoPassword Reason = "no_password"
	// ReasonEveryoneRequired: the instance requires two-factor
	// authentication of everyone already.
	ReasonEveryoneRequired Reason = "everyone_required"
	// ReasonGone: nobody has that ID any more.
	ReasonGone Reason = "gone"
	// ReasonFollowUpFailed: the change was made, but what follows it, such
	// as stopping their mail, failed.
	ReasonFollowUpFailed Reason = "follow_up_failed"
	// ReasonStopped: a long change was stopped before it reached them.
	ReasonStopped Reason = "stopped"
)

// BulkReason says why action would leave user out, or "" when it would
// change them. The change itself checks again when it's made.
func BulkReason(actorUserID string, action BulkAction, user auth.AdministratorUserSummary, policy auth.InstanceMFAPolicy) Reason {
	actions := ActionsFor(actorUserID, user, policy)
	switch action {
	case BulkDisable, BulkEnable, BulkSignOut:
		if user.ID == actorUserID {
			return ReasonYou
		}
	}
	if user.DeletionPending {
		return ReasonDeleting
	}
	unavailable := Reason(CodeUnavailable)
	switch action {
	case BulkDisable, BulkEnable:
		switch {
		case user.Status == auth.UserStatusPending:
			return ReasonPending
		case (action == BulkDisable) == (user.Status == auth.UserStatusDisabled):
			return ReasonUnchanged
		case !actions.SetStatus:
			return unavailable
		}
	case BulkRequireMFA, BulkClearMFA:
		require := action == BulkRequireMFA
		switch {
		case user.UserType == auth.UserTypeManagement:
			return ReasonAdministrator
		case user.MFARequired == require:
			return ReasonUnchanged
		case require && policy.RequiresAllUsers():
			return ReasonEveryoneRequired
		case !actions.SetMFARequirement:
			return unavailable
		}
	case BulkRequirePasswordChange:
		switch {
		case user.UserType != auth.UserTypeWebmail || user.IsAdmin:
			return ReasonAdministrator
		case user.Status == auth.UserStatusPending:
			return ReasonPending
		case !user.HasPassword:
			return ReasonNoPassword
		case user.PasswordChangeRequired:
			return ReasonUnchanged
		case !actions.RequirePasswordChange:
			return unavailable
		}
	case BulkAddToGroup, BulkRemoveFromGroup:
		// Whether they're in the group already is known once it's chosen.
		if user.UserType != auth.UserTypeWebmail {
			return ReasonAdministrator
		}
	case BulkSignOut:
		switch {
		case user.Status == auth.UserStatusPending:
			return ReasonPending
		// Disabling signed them out.
		case user.Status == auth.UserStatusDisabled:
			return ReasonUnchanged
		case !actions.SignOut:
			return unavailable
		}
	default:
		return Reason(CodeInvalid)
	}
	return ""
}

// BulkOutcome is what a bulk change did to one person.
type BulkOutcome struct {
	UserID   string
	Username string
	// Changed: the change was made to them. Reason can still say that
	// something after it failed.
	Changed bool
	Reason  Reason
	// Sessions is how many of their sessions the change ended.
	Sessions int64
	// Err is the error behind a failure, for the log.
	Err error
}

// BulkResult is what a bulk change did, person by person, in the order
// they were asked for.
type BulkResult struct {
	Action BulkAction
	// Group is the group a change to its members was made to.
	Group string
	// Correlation ties the change's records in the audit log together.
	Correlation string
	Outcomes    []BulkOutcome
	// Stopped is the refusal that stopped a long change to a group's
	// members partway, such as a group policy that would take something
	// from the next people. The people before it stay changed.
	Stopped error
}

// Changed counts the people the change was made to.
func (result *BulkResult) Changed() int {
	count := 0
	for _, outcome := range result.Outcomes {
		if outcome.Changed {
			count++
		}
	}
	return count
}

var (
	errBulkActionInvalid = errors.New("admin: unknown bulk change")
	errBulkNobody        = errors.New("admin: a bulk change needs someone to change")
	errBulkTooMany       = fmt.Errorf("admin: a bulk change takes at most %d people", MaxBulkPeople)
	errBulkNeedsGroup    = errors.New("admin: a change to a group's members names the group")
)

// Bulk makes action to each of the people userIDs name, at most
// MaxBulkPeople, each as their own change, recorded under one correlation
// ID. Someone the change doesn't apply to is left out, with the reason. It
// fails as a whole only when the administrator may not make the change at
// all; once changes start, a failure is that person's outcome.
func (s *Service) Bulk(ctx context.Context, actor Actor, action BulkAction, userIDs []string) (*BulkResult, error) {
	if !action.Valid() {
		return nil, errBulkActionInvalid
	}
	if action.ForGroup() {
		return nil, errBulkNeedsGroup
	}
	ids, err := bulkIDs(userIDs)
	if err != nil {
		return nil, err
	}
	if err := s.auth.RequireAdministratorPermission(ctx, actor.UserID, actor.SessionID, action.Permission()); err != nil {
		return nil, err
	}
	return s.bulk(ctx, actor, action, ids, LongBulk{})
}

// LongBulk is how a long bulk change runs (BulkLong).
type LongBulk struct {
	// Progress, when set, is told how many people the change has gone
	// through, after each one.
	Progress func(done, total int)
	// PersonContext, when set, is the context each person's change is made
	// in, such as one with a time limit, and the function that frees it.
	PersonContext func(context.Context) (context.Context, context.CancelFunc)
}

// BulkLong makes action to each of the people userIDs name, however many,
// as Bulk does, for a change that runs in the background. ctx should come
// from auth's VerifyLongChange, so the change keeps the verification it
// started with. Ending ctx stops the change: the people not reached yet
// are left out with ReasonStopped. It fails as a whole only as Bulk does,
// before any change is made.
func (s *Service) BulkLong(ctx context.Context, actor Actor, action BulkAction, userIDs []string, run LongBulk) (*BulkResult, error) {
	if !action.Valid() {
		return nil, errBulkActionInvalid
	}
	if action.ForGroup() {
		return nil, errBulkNeedsGroup
	}
	ids, err := bulkIDsUpTo(userIDs, -1)
	if err != nil {
		return nil, err
	}
	if err := s.auth.RequireAdministratorPermission(ctx, actor.UserID, actor.SessionID, action.Permission()); err != nil {
		return nil, err
	}
	return s.bulk(ctx, actor, action, ids, run)
}

// bulk makes action to the people ids name, loading them a page at a time
// just before their turn, so a long change sees them as they are then.
func (s *Service) bulk(ctx context.Context, actor Actor, action BulkAction, ids []string, run LongBulk) (*BulkResult, error) {
	policy, err := s.instanceMFAPolicy(ctx)
	if err != nil {
		return nil, err
	}
	correlation, err := newCorrelationID()
	if err != nil {
		return nil, err
	}
	ctx = audit.WithCorrelation(ctx, correlation)

	result := &BulkResult{Action: action, Correlation: correlation, Outcomes: make([]BulkOutcome, 0, len(ids))}
	// Losing the permission, or the session's verification, stops the
	// change for everyone after, and so does stopping a long change.
	var stopped Reason
	for start := 0; start < len(ids); start += MaxBulkPeople {
		page := ids[start:min(start+MaxBulkPeople, len(ids))]
		var people map[string]auth.AdministratorUserSummary
		if stopped == "" && ctx.Err() == nil {
			if people, err = s.bulkPeople(ctx, actor, page); err != nil && start == 0 {
				return nil, err
			} else if err != nil {
				// The people already changed stay changed; the rest are
				// told why they weren't.
				stopped = Reason(CodeOf(err))
				if ctx.Err() != nil {
					stopped = ReasonStopped
				}
			}
		}
		for _, id := range page {
			if stopped == "" && ctx.Err() != nil {
				stopped = ReasonStopped
			}
			user, found := people[id]
			outcome := BulkOutcome{UserID: id, Username: user.Username}
			switch {
			case stopped != "":
				outcome.Reason = stopped
			case !found:
				outcome.Reason = ReasonGone
			default:
				if outcome.Reason = BulkReason(actor.UserID, action, user, policy); outcome.Reason == "" {
					outcome = s.bulkChangeIn(ctx, actor, action, outcome, run.PersonContext)
					if code := Code(outcome.Reason); code == CodeForbidden || code == CodeVerificationRequired {
						stopped = outcome.Reason
					}
				}
			}
			result.Outcomes = append(result.Outcomes, outcome)
			if run.Progress != nil {
				run.Progress(len(result.Outcomes), len(ids))
			}
		}
	}
	return result, nil
}

// bulkChangeIn makes action to the person outcome names, in the context
// personContext gives when there is one.
func (s *Service) bulkChangeIn(ctx context.Context, actor Actor, action BulkAction, outcome BulkOutcome, personContext func(context.Context) (context.Context, context.CancelFunc)) BulkOutcome {
	if personContext == nil {
		return s.bulkChange(ctx, actor, action, outcome)
	}
	personCtx, cancel := personContext(ctx)
	defer cancel()
	return s.bulkChange(personCtx, actor, action, outcome)
}

// BulkGroup adds the people userIDs name to the group with groupID, or
// removes them, in one change recorded once for the group. Someone it
// doesn't apply to is left out with the reason, and someone already in, or
// already out, is unchanged. It fails as a whole when the change can't be
// made: the group is gone, or the administrator may not change it.
func (s *Service) BulkGroup(ctx context.Context, actor Actor, action BulkAction, groupID string, userIDs []string) (*BulkResult, error) {
	ids, err := s.bulkGroupStart(ctx, actor, action, groupID, userIDs, MaxBulkPeople)
	if err != nil {
		return nil, err
	}
	people, err := s.bulkPeople(ctx, actor, ids)
	if err != nil {
		return nil, err
	}
	policy, err := s.instanceMFAPolicy(ctx)
	if err != nil {
		return nil, err
	}
	result := &BulkResult{Action: action}
	outcomes, group, err := s.bulkGroupBatch(ctx, actor, action, groupID, ids, people, policy)
	if err != nil {
		return nil, err
	}
	result.Group, result.Outcomes = group, outcomes
	return result, nil
}

// BulkGroupLong adds the people userIDs name to the group with groupID, or
// removes them, however many, for a change that runs in the background:
// MaxBulkPeople at a time, each batch a group change recorded once, all
// under one correlation ID. Before the first batch it tries the whole
// change without making it, so a change that would be refused, such as
// one taking a way to sign in from people, fails as a whole, as BulkGroup
// does. A batch refused later stops the change there: its people and the
// rest are left out, with the refusal in Stopped. Ending ctx stops it as
// BulkLong does.
func (s *Service) BulkGroupLong(ctx context.Context, actor Actor, action BulkAction, groupID string, userIDs []string, run LongBulk) (*BulkResult, error) {
	ids, err := s.TryBulkGroup(ctx, actor, action, groupID, userIDs)
	if err != nil {
		return nil, err
	}
	policy, err := s.instanceMFAPolicy(ctx)
	if err != nil {
		return nil, err
	}
	correlation, err := newCorrelationID()
	if err != nil {
		return nil, err
	}
	ctx = audit.WithCorrelation(ctx, correlation)

	result := &BulkResult{Action: action, Correlation: correlation, Outcomes: make([]BulkOutcome, 0, len(ids))}
	var stopped Reason
	for start := 0; start < len(ids); start += MaxBulkPeople {
		page := ids[start:min(start+MaxBulkPeople, len(ids))]
		if stopped == "" && ctx.Err() != nil {
			stopped = ReasonStopped
		}
		var outcomes []BulkOutcome
		if stopped == "" {
			people, err := s.bulkPeople(ctx, actor, page)
			if err == nil {
				var group string
				if outcomes, group, err = s.bulkGroupBatch(ctx, actor, action, groupID, page, people, policy); err == nil {
					result.Group = group
				}
			}
			if err != nil {
				outcomes, stopped = nil, Reason(CodeOf(err))
				if ctx.Err() != nil {
					stopped = ReasonStopped
				} else {
					result.Stopped = err
				}
			}
		}
		if outcomes == nil {
			for _, id := range page {
				outcomes = append(outcomes, BulkOutcome{UserID: id, Reason: stopped})
			}
		}
		result.Outcomes = append(result.Outcomes, outcomes...)
		if run.Progress != nil {
			run.Progress(len(result.Outcomes), len(ids))
		}
	}
	if result.Group == "" {
		if detail, err := s.Group(ctx, actor, groupID); err == nil {
			result.Group = detail.Group.Name
		}
	}
	return result, nil
}

// TryBulkGroup checks a change to the members of the group with groupID,
// however many people userIDs name, without making it: it fails as
// BulkGroup would, such as for a change that takes a way to sign in from
// people. It returns the people, each once, for BulkGroupLong, which
// checks again when it starts.
func (s *Service) TryBulkGroup(ctx context.Context, actor Actor, action BulkAction, groupID string, userIDs []string) ([]string, error) {
	ids, err := s.bulkGroupStart(ctx, actor, action, groupID, userIDs, -1)
	if err != nil {
		return nil, err
	}
	policy, err := s.instanceMFAPolicy(ctx)
	if err != nil {
		return nil, err
	}
	// Whom the change applies to now, to try it on them all.
	var eligible []string
	for start := 0; start < len(ids); start += MaxBulkPeople {
		page := ids[start:min(start+MaxBulkPeople, len(ids))]
		people, err := s.bulkPeople(ctx, actor, page)
		if err != nil {
			return nil, err
		}
		for _, id := range page {
			if user, found := people[id]; found && BulkReason(actor.UserID, action, user, policy) == "" {
				eligible = append(eligible, id)
			}
		}
	}
	if len(eligible) > 0 {
		if err := s.tryGroupChange(ctx, actor, action, groupID, eligible); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// bulkGroupStart checks a change to a group's members before it starts:
// the change, the group named, at most limit people (any number when
// limit is negative), and the administrator's permission. It returns the
// people, each once.
func (s *Service) bulkGroupStart(ctx context.Context, actor Actor, action BulkAction, groupID string, userIDs []string, limit int) ([]string, error) {
	if !action.ForGroup() {
		return nil, errBulkActionInvalid
	}
	if strings.TrimSpace(groupID) == "" {
		return nil, errBulkNeedsGroup
	}
	ids, err := bulkIDsUpTo(userIDs, limit)
	if err != nil {
		return nil, err
	}
	if err := s.auth.RequireAdministratorPermission(ctx, actor.UserID, actor.SessionID, action.Permission()); err != nil {
		return nil, err
	}
	return ids, nil
}

// tryGroupChange tries adding the people ids name to the group, or
// removing them, without making the change, and returns the refusal the
// change would meet, as AddToGroup and RemoveFromGroup would.
func (s *Service) tryGroupChange(ctx context.Context, actor Actor, action BulkAction, groupID string, ids []string) error {
	return s.withPolicyImpact(ctx, auth.PolicyImpactChoice{}, func(impact auth.PolicyImpactChoice) error {
		options := auth.ChangeGroupMembersOptions{
			ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, GroupID: groupID, UserIDs: ids, Impact: impact, DryRun: true,
		}
		if action == BulkAddToGroup {
			options.TwoFactor = auth.TwoFactorChoice{Confirmed: true}
			_, err := s.auth.AddGroupMembers(ctx, options)
			return err
		}
		_, err := s.auth.RemoveGroupMembers(ctx, options)
		return err
	})
}

// bulkGroupBatch adds the people ids name to the group, or removes them,
// in one change, people holding those of them that were found. It returns
// each one's outcome and the group's name. An error is the whole batch's
// refusal; nobody in it was changed.
func (s *Service) bulkGroupBatch(ctx context.Context, actor Actor, action BulkAction, groupID string, ids []string, people map[string]auth.AdministratorUserSummary, policy auth.InstanceMFAPolicy) ([]BulkOutcome, string, error) {
	outcomes := make([]BulkOutcome, 0, len(ids))
	var eligible []string
	for _, id := range ids {
		user, found := people[id]
		outcome := BulkOutcome{UserID: id, Username: user.Username}
		if !found {
			outcome.Reason = ReasonGone
		} else if outcome.Reason = BulkReason(actor.UserID, action, user, policy); outcome.Reason == "" {
			eligible = append(eligible, id)
		}
		outcomes = append(outcomes, outcome)
	}
	if len(eligible) == 0 {
		detail, err := s.Group(ctx, actor, groupID)
		if err != nil {
			return nil, "", err
		}
		return outcomes, detail.Group.Name, nil
	}
	var change *auth.GroupMembershipChange
	var err error
	// The people a group's policies newly require two-factor sign-in of
	// set it up at their next sign-in. A change that takes a way to sign
	// in from people who use it is refused: they could be shut out, which
	// the bulk result doesn't ask about. So is one that takes something
	// else from them, such as mailboxes that would stop connecting.
	if action == BulkAddToGroup {
		change, err = s.AddToGroup(ctx, actor, groupID, eligible, auth.TwoFactorChoice{Confirmed: true}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{})
	} else {
		change, err = s.RemoveFromGroup(ctx, actor, groupID, eligible, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{})
	}
	if err != nil {
		return nil, "", err
	}
	changed := make(map[string]bool, len(change.ChangedIDs))
	for _, id := range change.ChangedIDs {
		changed[id] = true
	}
	for i, outcome := range outcomes {
		if outcome.Reason != "" {
			continue
		}
		if changed[outcome.UserID] {
			outcomes[i].Changed = true
		} else {
			outcomes[i].Reason = ReasonUnchanged
		}
	}
	return outcomes, change.Group.Name, nil
}

// bulkIDs are the people a bulk change names, each once.
func bulkIDs(userIDs []string) ([]string, error) {
	return bulkIDsUpTo(userIDs, MaxBulkPeople)
}

// bulkIDsUpTo are the people a bulk change names, each once, at most limit
// of them, or any number when limit is negative.
func bulkIDsUpTo(userIDs []string, limit int) ([]string, error) {
	ids := make([]string, 0, len(userIDs))
	seen := make(map[string]bool, len(userIDs))
	for _, id := range userIDs {
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	switch {
	case len(ids) == 0:
		return nil, errBulkNobody
	case limit >= 0 && len(ids) > limit:
		return nil, errBulkTooMany
	}
	return ids, nil
}

// bulkPeople loads the people ids name, at most MaxBulkPeople, by ID.
func (s *Service) bulkPeople(ctx context.Context, actor Actor, ids []string) (map[string]auth.AdministratorUserSummary, error) {
	page, err := s.auth.ListAdministratorUserPage(ctx, actor.UserID, actor.SessionID, auth.AdministratorUserQuery{UserIDs: ids, Limit: MaxBulkPeople})
	if err != nil {
		return nil, err
	}
	people := make(map[string]auth.AdministratorUserSummary, len(page.Users))
	for _, user := range page.Users {
		people[user.ID] = user
	}
	return people, nil
}

// instanceMFAPolicy is the instance's two-factor policy, which bulk
// changes' reasons depend on.
func (s *Service) instanceMFAPolicy(ctx context.Context) (auth.InstanceMFAPolicy, error) {
	policy, err := s.auth.InstanceSecurityPolicy(ctx)
	if err != nil {
		return "", fmt.Errorf("load the instance's two-factor policy: %w", err)
	}
	return policy.MFA, nil
}

// bulkChange makes action to the person outcome names.
func (s *Service) bulkChange(ctx context.Context, actor Actor, action BulkAction, outcome BulkOutcome) BulkOutcome {
	var changed bool
	var err error
	switch action {
	case BulkDisable, BulkEnable:
		status := auth.UserStatusDisabled
		if action == BulkEnable {
			status = auth.UserStatusActive
		}
		var result *auth.SetAdministratorUserStatusResult
		if result, err = s.SetStatus(ctx, actor, outcome.UserID, status); result != nil {
			changed, outcome.Sessions = result.Changed, result.RevokedSessions
		}
	case BulkRequireMFA, BulkClearMFA:
		var result *auth.SetAdministratorUserMFAPolicyResult
		// A new requirement takes the dialog's default: a passkey is enough.
		// Someone already required was left out before.
		require := action == BulkRequireMFA
		if result, err = s.SetMFARequirement(ctx, actor, outcome.UserID, require, require); result != nil {
			changed = result.Changed
		}
	case BulkRequirePasswordChange:
		// Someone already asked to change it was left out before.
		err = s.RequirePasswordChange(ctx, actor, outcome.UserID)
		changed = err == nil
	case BulkSignOut:
		var result *auth.SignOutAdministratorUserResult
		if result, err = s.SignOut(ctx, actor, outcome.UserID); result != nil {
			outcome.Sessions = result.RevokedSessions
			changed = result.RevokedSessions > 0 || result.RevokedAIAccess > 0 || result.EndedPushDevices > 0
		}
	}
	var hookErr *HookError
	switch {
	case errors.As(err, &hookErr):
		outcome.Changed, outcome.Reason, outcome.Err = changed, ReasonFollowUpFailed, hookErr.Err
	case err != nil:
		outcome.Reason, outcome.Err = Reason(CodeOf(err)), err
	case !changed:
		outcome.Reason = ReasonUnchanged
	default:
		outcome.Changed = true
	}
	return outcome
}

func newCorrelationID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("name the bulk change: %w", err)
	}
	return hex.EncodeToString(id[:]), nil
}
