package admin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// lossHooks say a policy change takes losses, and remember whose settings
// they were asked about.
type lossHooks struct {
	recordedHooks
	losses []PolicyLoss
	asked  []string
}

func (hooks *lossHooks) PolicyLosses(_ context.Context, impact policy.Impact) ([]PolicyLoss, error) {
	hooks.asked = impact.People()
	return hooks.losses, nil
}

// A policy change that takes something waits to be confirmed, with what;
// one that changes people's settings and takes nothing goes through.
func TestPolicyChangesWaitOnlyWhenTheyTakeSomething(t *testing.T) {
	hooks := &lossHooks{losses: []PolicyLoss{{Setting: policy.MailExport.Key, What: "exports_pause", Count: 1, People: 1}}}
	service, db, actor := newTestService(t, hooks)
	ctx := t.Context()
	exportOff := []policy.ValueChange{{Key: policy.MailExport.Key, JSON: json.RawMessage(`false`)}}
	_, err := service.SetPolicyValues(ctx, actor, policy.DefaultID, 0, exportOff, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{})
	var waiting *PolicyImpactError
	if !errors.As(err, &waiting) || CodeOf(err) != CodePolicyImpact || len(waiting.Losses) != 1 || waiting.Losses[0].What != "exports_pause" {
		t.Fatalf("a change that takes something = %v", err)
	}
	if len(hooks.asked) != 1 || hooks.asked[0] != "milo-rivers" {
		t.Fatalf("the hooks were asked about %v, want Milo", hooks.asked)
	}
	stored := func() bool {
		t.Helper()
		effective, err := policy.ForUser(ctx, db.Read(), "milo-rivers")
		if err != nil {
			t.Fatal(err)
		}
		return effective.Bool(policy.MailExport)
	}
	if !stored() {
		t.Fatal("a change waiting to be confirmed was made")
	}
	if _, err := service.SetPolicyValues(ctx, actor, policy.DefaultID, 0, exportOff, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{Confirmed: true}); err != nil || stored() {
		t.Fatalf("the confirmed change = %v, export still on: %v", err, stored())
	}

	hooks.losses = nil
	exportOn := []policy.ValueChange{{Key: policy.MailExport.Key, JSON: json.RawMessage(`true`)}}
	if _, err := service.SetPolicyValues(ctx, actor, policy.DefaultID, 1, exportOn, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{}); err != nil || !stored() {
		t.Fatalf("a change that takes nothing = %v, export on: %v", err, stored())
	}
}
