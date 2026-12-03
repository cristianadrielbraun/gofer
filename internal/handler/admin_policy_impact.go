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
	"github.com/cristianadrielbraun/gofer/internal/policy"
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
			More: loss.Count - len(loss.Examples),
		}
		if setting, ok := policy.Lookup(loss.Setting); ok {
			view.Setting = i18n.T(ctx, setting.Label)
		}
		for _, example := range loss.Examples {
			view.Examples = append(view.Examples, views.AdminPolicyImpactExample{UserID: example.UserID, Username: example.Username, Name: example.Name})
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
// settings it changes, each from their own store.
func (hooks adminRuntimeHooks) PolicyLosses(ctx context.Context, impact policy.Impact) ([]admin.PolicyLoss, error) {
	h := hooks.h
	actor := auth.GetCurrentUser(ctx)
	if actor == nil {
		return nil, errors.New("count what a policy change takes: no administrator signed in")
	}
	var losses []admin.PolicyLoss
	mailboxes, err := h.adminMailboxesThatStop(ctx, actor, impact)
	if err != nil {
		return nil, err
	}
	if mailboxes != nil {
		losses = append(losses, *mailboxes)
	}
	return losses, nil
}

// adminMailListSettings are the settings that decide which mailboxes
// people can connect.
var adminMailListSettings = []*policy.Setting{policy.MailAccountTypes, policy.MailAllowedServers, policy.MailAllowedDomains, policy.MailAllowedProviders}

// adminMailboxesThatStop counts the mailboxes the change's allowed mail
// lists refuse that the lists before it let in: they stop connecting.
// nil when there are none.
func (h *Handler) adminMailboxesThatStop(ctx context.Context, actor *auth.User, impact policy.Impact) (*admin.PolicyLoss, error) {
	people := map[string]bool{}
	setting := ""
	for _, list := range adminMailListSettings {
		for _, change := range impact.Changes[list.Key] {
			people[change.UserID] = true
			if setting == "" {
				setting = list.Key
			}
		}
	}
	if len(people) == 0 {
		return nil, nil
	}
	loss := &admin.PolicyLoss{Setting: setting, What: "mailboxes_stop"}
	var examples []admin.PolicyLossExample
	for _, id := range impact.People() {
		if !people[id] {
			continue
		}
		before, after := policy.MailAllowlistOf(impact.Before[id]), policy.MailAllowlistOf(impact.After[id])
		mailboxes, err := h.adminPersonMailboxes(ctx, actor, id)
		if err != nil {
			return nil, fmt.Errorf("read the mailboxes of someone a policy change reaches: %w", err)
		}
		stopped := 0
		for _, mailbox := range mailboxes {
			if before.CheckMailboxTransports(mailbox.DiagnosticTransportAccount) != nil ||
				after.CheckMailboxTransports(mailbox.DiagnosticTransportAccount) == nil {
				continue
			}
			stopped++
			name := strings.TrimSpace(mailbox.DisplayName)
			if name == "" {
				name = mailbox.Email
			}
			examples = append(examples, admin.PolicyLossExample{UserID: id, Name: name})
		}
		if stopped > 0 {
			loss.Count += stopped
			loss.People++
		}
	}
	if loss.Count == 0 {
		return nil, nil
	}
	var err error
	loss.Examples, err = h.adminFirstLossExamples(ctx, examples)
	return loss, err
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
