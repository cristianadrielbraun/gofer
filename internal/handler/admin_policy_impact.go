package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// A policy change that takes something from people who use it now waits
// for the administrator to confirm, having seen what (admin.withPolicyImpact
// asks these hooks). The page shows it, and sends the same form again with
// the answer.

// adminPolicyImpactExamples is how many of each loss the dialog names.
const adminPolicyImpactExamples = 5

// adminPolicyImpactChoice is the answer the form carries, if any.
func adminPolicyImpactChoice(r *http.Request) auth.PolicyImpactChoice {
	return auth.PolicyImpactChoice{Confirmed: r.PostFormValue("confirm_policy_impact") == "1"}
}

// adminPolicyImpactConfirmation is the question to ask about err, or nil
// when err isn't a change waiting for one.
func adminPolicyImpactConfirmation(ctx context.Context, r *http.Request, err error) *views.AdminPolicyImpactConfirm {
	var waiting *admin.PolicyImpactError
	if !errors.As(err, &waiting) {
		return nil
	}
	confirm := &views.AdminPolicyImpactConfirm{
		Action: r.URL.Path, CSRFToken: auth.CSRFToken(ctx, http.MethodPost, r.URL.Path),
		Fields: adminResentFields(r, "confirm_policy_impact"),
	}
	for _, loss := range waiting.Losses {
		view := views.AdminPolicyImpactLoss{
			Text: i18n.N(ctx, "admin.policy_impact."+loss.What, loss.Count, "count", i18n.Number(ctx, loss.Count), "people", i18n.N(ctx, "admin.policy_impact.people", loss.People, "count", i18n.Number(ctx, loss.People))),
			More: loss.People - len(loss.Examples),
		}
		if loss.Named {
			view.More = loss.Count - len(loss.Examples)
		}
		if setting, ok := policy.Lookup(loss.Setting); ok {
			view.Setting = i18n.T(ctx, setting.Label)
		}
		for _, example := range loss.Examples {
			view.Examples = append(view.Examples, views.AdminPolicyImpactExample{UserID: example.UserID, Username: example.Username, Name: example.Name, Tab: example.Tab})
		}
		confirm.Losses = append(confirm.Losses, view)
	}
	return confirm
}

// adminPolicyImpactRefusal says what a refused change would take, where
// the page can't ask, such as a bulk change from the Users list.
func adminPolicyImpactRefusal(ctx context.Context, err error) string {
	count := 0
	var waiting *admin.PolicyImpactError
	if errors.As(err, &waiting) {
		for _, loss := range waiting.Losses {
			count += loss.People
		}
	}
	return i18n.N(ctx, "admin.policy_impact.refused", count, "count", i18n.Number(ctx, count))
}

// PolicyLosses says what a policy change takes from the people whose
// settings it changes, each from what they use now. Only the people a
// change could take something from are read: a setting turned off for
// someone who had it on, a lower limit, a lock where they had a choice.
func (hooks adminRuntimeHooks) PolicyLosses(ctx context.Context, impact policy.Impact) ([]admin.PolicyLoss, error) {
	h := hooks.h
	actor := auth.GetCurrentUser(ctx)
	if actor == nil {
		return nil, errors.New("count what a policy change takes: no administrator signed in")
	}
	counter := &adminLossCounter{h: h, ctx: ctx, actor: actor, impact: impact, uses: map[string]storage.PolicyUse{}}
	for _, count := range []func() (*admin.PolicyLoss, error){
		counter.mailboxesThatStop, counter.overAccountLimit, counter.exportsThatPause, counter.importsThatPause,
		counter.subscriptionsThatStop, counter.devicesThatStop, counter.slowerSync, counter.lessKeptMail,
	} {
		loss, err := count()
		if err != nil {
			return nil, err
		}
		if loss != nil {
			counter.losses = append(counter.losses, *loss)
		}
	}
	if err := counter.choicesOverridden(); err != nil {
		return nil, err
	}
	return counter.losses, nil
}

// adminLossCounter counts what one policy change takes, reading each
// person's use once.
type adminLossCounter struct {
	h      *Handler
	ctx    context.Context
	actor  *auth.User
	impact policy.Impact
	uses   map[string]storage.PolicyUse
	losses []admin.PolicyLoss
}

// use is what the person with id uses now, read from their own store.
func (c *adminLossCounter) use(id string) (storage.PolicyUse, error) {
	if use, ok := c.uses[id]; ok {
		return use, nil
	}
	var use storage.PolicyUse
	var err error
	if c.h.ownedMailbox == nil {
		use, err = c.h.db.ReadPolicyUse(c.ctx, id)
	} else {
		readCtx, cancel := c.h.ownedAdminDiagnosticContext(c.ctx)
		defer cancel()
		var data storage.UserDiagnostics
		data, err = c.h.ownedMailbox.userStorage.ReadUserDiagnostics(readCtx, storage.DiagnosticsActor{ID: c.actor.ID, AuthVersion: c.actor.AuthVersion}, id, storage.UserDiagnosticsPolicyUse)
		use = data.PolicyUse
	}
	if err != nil {
		return use, fmt.Errorf("read what someone a policy change reaches uses: %w", err)
	}
	c.uses[id] = use
	return use, nil
}

// people are those whose setting changes the way taking says, in ID order.
func (c *adminLossCounter) people(setting *policy.Setting, taking func(before, after policy.Resolved) bool) []policy.Change {
	var changes []policy.Change
	for _, change := range c.impact.Changes[setting.Key] {
		if taking(change.Before, change.After) {
			changes = append(changes, change)
		}
	}
	return changes
}

// turnedOff is an on/off setting going from on to off.
func turnedOff(before, after policy.Resolved) bool {
	was, _ := before.Value.(bool)
	now, _ := after.Value.(bool)
	return was && !now
}

// loss counts, for each of changes' people, how many of what they use
// count finds, naming them; nil when there are none.
func (c *adminLossCounter) loss(setting *policy.Setting, what, tab string, changes []policy.Change, count func(change policy.Change, use storage.PolicyUse) ([]string, error)) (*admin.PolicyLoss, error) {
	loss := &admin.PolicyLoss{Setting: setting.Key, What: what}
	var examples []admin.PolicyLossExample
	for _, change := range changes {
		use, err := c.use(change.UserID)
		if err != nil {
			return nil, err
		}
		names, err := count(change, use)
		if err != nil {
			return nil, err
		}
		if len(names) == 0 {
			continue
		}
		loss.Count += len(names)
		loss.People++
		// Things without names of their own are named by whose they are.
		if names[0] == "" {
			examples = append(examples, admin.PolicyLossExample{UserID: change.UserID, Tab: tab})
			continue
		}
		loss.Named = true
		for _, name := range names {
			examples = append(examples, admin.PolicyLossExample{UserID: change.UserID, Name: name, Tab: tab})
		}
	}
	if loss.Count == 0 {
		return nil, nil
	}
	var err error
	loss.Examples, err = c.h.adminFirstLossExamples(c.ctx, examples)
	return loss, err
}

// adminMailListSettings are the settings that decide which mailboxes
// people can connect.
var adminMailListSettings = []*policy.Setting{policy.MailAccountTypes, policy.MailAllowedServers, policy.MailAllowedDomains, policy.MailAllowedProviders}

// mailboxesThatStop counts the mailboxes the change's allowed mail lists
// refuse that the lists before it let in: they stop connecting.
func (c *adminLossCounter) mailboxesThatStop() (*admin.PolicyLoss, error) {
	var setting *policy.Setting
	seen := map[string]bool{}
	var changes []policy.Change
	for _, list := range adminMailListSettings {
		for _, change := range c.impact.Changes[list.Key] {
			if setting == nil {
				setting = list
			}
			if !seen[change.UserID] {
				seen[change.UserID] = true
				changes = append(changes, change)
			}
		}
	}
	if setting == nil {
		return nil, nil
	}
	return c.loss(setting, "mailboxes_stop", views.AdminUserTabMailboxes, changes, func(change policy.Change, use storage.PolicyUse) ([]string, error) {
		before, after := policy.MailAllowlistOf(c.impact.Before[change.UserID]), policy.MailAllowlistOf(c.impact.After[change.UserID])
		var stopped []string
		for _, mailbox := range use.Mailboxes {
			if before.CheckMailboxTransports(mailbox.DiagnosticTransportAccount) == nil &&
				after.CheckMailboxTransports(mailbox.DiagnosticTransportAccount) != nil {
				stopped = append(stopped, adminMailboxName(mailbox))
			}
		}
		return stopped, nil
	})
}

// adminMailboxName is a mailbox's name as people see it.
func adminMailboxName(mailbox storage.AdminMailbox) string {
	if name := strings.TrimSpace(mailbox.DisplayName); name != "" {
		return name
	}
	return mailbox.Email
}

// overAccountLimit counts the people a lower account limit leaves with
// more accounts than it allows, who weren't over before: they keep them,
// and can't add another. 0 is no limit.
func (c *adminLossCounter) overAccountLimit() (*admin.PolicyLoss, error) {
	limit := func(resolved policy.Resolved) int {
		value, _ := resolved.Value.(int)
		return value
	}
	changes := c.people(policy.MailMaxAccounts, func(before, after policy.Resolved) bool {
		return limit(after) != 0 && (limit(before) == 0 || limit(after) < limit(before))
	})
	return c.loss(policy.MailMaxAccounts, "over_account_limit", views.AdminUserTabMailboxes, changes, func(change policy.Change, use storage.PolicyUse) ([]string, error) {
		have, was, now := len(use.Mailboxes), limit(change.Before), limit(change.After)
		if have > now && (was == 0 || have <= was) {
			return []string{""}, nil
		}
		return nil, nil
	})
}

// exportsThatPause counts the exports turning export off pauses, and the
// finished ones it keeps from being downloaded until it's allowed again.
func (c *adminLossCounter) exportsThatPause() (*admin.PolicyLoss, error) {
	jobs := c.h.mailJobsHandler().mailExports
	if jobs == nil {
		return nil, nil
	}
	return c.loss(policy.MailExport, "exports_pause", views.AdminUserTabPolicy, c.people(policy.MailExport, turnedOff), func(change policy.Change, _ storage.PolicyUse) ([]string, error) {
		owned, err := jobs.jobs(change.UserID)
		if err != nil {
			return nil, fmt.Errorf("list someone's exports: %w", err)
		}
		var names []string
		for _, job := range owned {
			switch job.State {
			case mailJobRunning, mailJobPaused, mailJobDone:
				names = append(names, adminJobAccountName(job.AccountName, job.AccountEmail))
			}
		}
		return names, nil
	})
}

// importsThatPause counts the imports turning import off pauses.
func (c *adminLossCounter) importsThatPause() (*admin.PolicyLoss, error) {
	jobs := c.h.mailJobsHandler().mailImports
	if jobs == nil {
		return nil, nil
	}
	return c.loss(policy.MailImport, "imports_pause", views.AdminUserTabPolicy, c.people(policy.MailImport, turnedOff), func(change policy.Change, _ storage.PolicyUse) ([]string, error) {
		owned, err := jobs.jobs(change.UserID)
		if err != nil {
			return nil, fmt.Errorf("list someone's imports: %w", err)
		}
		var names []string
		for _, job := range owned {
			switch job.State {
			case mailJobRunning, mailJobPaused, mailJobReview:
				names = append(names, adminJobAccountName("", job.AccountEmail))
			}
		}
		return names, nil
	})
}

// adminJobAccountName names the account a job is for, if it says.
func adminJobAccountName(name, email string) string {
	if name = strings.TrimSpace(name); name != "" {
		return name
	}
	return email
}

// mailJobsHandler is the handler that runs people's exports and imports:
// with a store per person, theirs.
func (h *Handler) mailJobsHandler() *Handler {
	if h.ownedMailbox != nil {
		return h.ownedMailbox
	}
	return h
}

// subscriptionsThatStop counts the calendar subscriptions turning them off
// stops refreshing.
func (c *adminLossCounter) subscriptionsThatStop() (*admin.PolicyLoss, error) {
	return c.loss(policy.CalendarSubscriptions, "subscriptions_stop", views.AdminUserTabPolicy, c.people(policy.CalendarSubscriptions, turnedOff), func(_ policy.Change, use storage.PolicyUse) ([]string, error) {
		return make([]string, use.CalendarSubscriptions), nil
	})
}

// devicesThatStop counts the devices turning Web Push off stops sending
// notifications to.
func (c *adminLossCounter) devicesThatStop() (*admin.PolicyLoss, error) {
	return c.loss(policy.WebPush, "push_stop", views.AdminUserTabPolicy, c.people(policy.WebPush, turnedOff), func(change policy.Change, _ storage.PolicyUse) ([]string, error) {
		// Devices are kept in the system database, in every mode.
		count, err := c.h.db.CountWebPushSubscriptions(c.ctx, change.UserID)
		return make([]string, count), err
	})
}

// slowerSync counts the people with accounts a higher minimum checks less
// often than before.
func (c *adminLossCounter) slowerSync() (*admin.PolicyLoss, error) {
	minutes := func(resolved policy.Resolved) int {
		value, _ := resolved.Value.(int)
		return value
	}
	changes := c.people(policy.MinSyncInterval, func(before, after policy.Resolved) bool { return minutes(after) > minutes(before) })
	return c.loss(policy.MinSyncInterval, "sync_slower", views.AdminUserTabPolicy, changes, func(change policy.Change, use storage.PolicyUse) ([]string, error) {
		if len(use.Mailboxes) > 0 && use.SyncInterval < minutes(change.After) && use.SyncInterval >= minutes(change.Before) {
			return []string{""}, nil
		}
		return nil, nil
	})
}

// lessKeptMail counts the accounts a lower limit on mail kept on the server
// keeps less of than before: what Gofer downloaded on its own beyond it is
// removed. Each is named, as people know their accounts by name.
func (c *adminLossCounter) lessKeptMail() (*admin.PolicyLoss, error) {
	level := func(resolved policy.Resolved) models.KeepContent {
		value, _ := resolved.Value.(string)
		return policy.KeepContentLevel(value)
	}
	changes := c.people(policy.MaxKeepContent, func(before, after policy.Resolved) bool { return level(after).Rank() < level(before).Rank() })
	return c.loss(policy.MaxKeepContent, "keep_less", views.AdminUserTabMailboxes, changes, func(change policy.Change, use storage.PolicyUse) ([]string, error) {
		before := policy.KeepContentLimits{MaxLevel: level(change.Before)}
		after := policy.KeepContentLimits{MaxLevel: level(change.After)}
		var less []string
		for _, mailbox := range use.Mailboxes {
			if before.Level(mailbox.KeepContent).Rank() > after.Level(mailbox.KeepContent).Rank() {
				less = append(less, adminMailboxName(mailbox))
			}
		}
		return less, nil
	})
}

// choicesOverridden counts, for each preference the change locks, the
// people whose own choice the lock now overrides and didn't before: a new
// lock, or a lock moved to another value. Their choice comes back when
// it's unlocked.
func (c *adminLossCounter) choicesOverridden() error {
	for _, setting := range policy.Settings() {
		if setting.Preference == "" {
			continue
		}
		overrides := func(resolved policy.Resolved, use storage.PolicyUse) bool {
			return resolved.Locked && storage.PreferenceOverridden(use.UISettings, setting.Preference, fmt.Sprint(resolved.Value))
		}
		changes := c.people(setting, func(before, after policy.Resolved) bool {
			return after.Locked && (!before.Locked || fmt.Sprint(before.Value) != fmt.Sprint(after.Value))
		})
		loss, err := c.loss(setting, "choice_overridden", views.AdminUserTabPolicy, changes, func(change policy.Change, use storage.PolicyUse) ([]string, error) {
			if overrides(change.After, use) && !overrides(change.Before, use) {
				return []string{""}, nil
			}
			return nil, nil
		})
		if err != nil {
			return err
		}
		if loss != nil {
			c.losses = append(c.losses, *loss)
		}
	}
	return nil
}

// adminFirstLossExamples names whose each example is and keeps the first
// few, by username and then name.
func (h *Handler) adminFirstLossExamples(ctx context.Context, examples []admin.PolicyLossExample) ([]admin.PolicyLossExample, error) {
	usernames := map[string]string{}
	for i := range examples {
		id := examples[i].UserID
		if _, ok := usernames[id]; !ok {
			user, err := h.auth.GetUserByID(ctx, id)
			if err != nil {
				return nil, fmt.Errorf("name someone a policy change reaches: %w", err)
			}
			usernames[id] = user.Username
		}
		examples[i].Username = usernames[id]
	}
	sort.SliceStable(examples, func(i, j int) bool {
		if examples[i].Username != examples[j].Username {
			return examples[i].Username < examples[j].Username
		}
		return examples[i].Name < examples[j].Name
	})
	if len(examples) > adminPolicyImpactExamples {
		examples = examples[:adminPolicyImpactExamples]
	}
	return examples, nil
}
