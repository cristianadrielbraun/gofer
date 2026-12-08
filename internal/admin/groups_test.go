package admin

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

func TestGroupChangesSayWhyTheyWereRefused(t *testing.T) {
	service, _, actor := newTestService(t, nil)
	ctx := t.Context()
	field, err := service.CreateGroup(ctx, actor, "Field team", "")
	if err != nil {
		t.Fatal(err)
	}
	if change, err := service.AddToGroup(ctx, actor, field.ID, []string{"milo-rivers"}, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{}); err != nil || len(change.Changed) != 1 {
		t.Fatalf("AddToGroup = %+v, %v", change, err)
	}
	tooMany := make([]string, MaxBulkPeople+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("person-%03d", i)
	}
	for _, test := range []struct {
		name string
		err  func() error
		want Code
	}{
		{"same name", func() error { _, err := service.CreateGroup(ctx, actor, "field TEAM", ""); return err }, CodeNameTaken},
		{"empty name", func() error { _, err := service.CreateGroup(ctx, actor, "  ", ""); return err }, CodeInvalid},
		{"long description", func() error {
			_, err := service.CreateGroup(ctx, actor, "Night shift", strings.Repeat("d", 501))
			return err
		}, CodeInvalid},
		{"old page", func() error { _, err := service.UpdateGroup(ctx, actor, field.ID, 9, "Field crew", ""); return err }, CodeStale},
		{"missing group", func() error {
			_, err := service.DeleteGroup(ctx, actor, "no-such-group", 1, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{})
			return err
		}, CodeUnavailable},
		{"an administrator", func() error {
			_, err := service.AddToGroup(ctx, actor, field.ID, []string{"head-admin"}, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{})
			return err
		}, CodeUnavailable},
		{"nobody", func() error {
			_, err := service.RemoveFromGroup(ctx, actor, field.ID, nil, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{})
			return err
		}, CodeInvalid},
		{"too many", func() error {
			_, err := service.AddToGroup(ctx, actor, field.ID, tooMany, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{})
			return err
		}, CodeTooMany},
		{"webmail user", func() error {
			_, err := service.ListGroups(ctx, Actor{UserID: "milo-rivers", SessionID: "milo-session"})
			return err
		}, CodeForbidden},
	} {
		if err := test.err(); CodeOf(err) != test.want {
			t.Errorf("%s: %v (%s), want %s", test.name, err, CodeOf(err), test.want)
		}
	}
	groups, err := service.GroupsOf(ctx, actor, "milo-rivers")
	if err != nil || len(groups) != 1 || groups[0].Name != "Field team" || groups[0].MemberCount != 1 {
		t.Fatalf("Milo's groups = %+v, %v", groups, err)
	}
}

func TestBulkGroupChangesEveryoneItAppliesToAtOnce(t *testing.T) {
	service, db, actor := newTestService(t, nil)
	ctx := t.Context()
	now := time.Now().UTC()
	for _, id := range []string{"noor-hale", "ines-moreau"} {
		if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized, status, auth_version, user_type, is_admin, created_at, updated_at)
			VALUES (?, ?, ?, 'active', 1, 'webmail', 0, ?, ?)`, id, id, id, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Write().Exec(`UPDATE users SET status = 'disabled', deletion_pending = 1 WHERE id = 'ines-moreau'`); err != nil {
		t.Fatal(err)
	}
	field, err := service.CreateGroup(ctx, actor, "Field team", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AddToGroup(ctx, actor, field.ID, []string{"milo-rivers"}, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{}); err != nil {
		t.Fatal(err)
	}

	result, err := service.BulkGroup(ctx, actor, BulkAddToGroup, field.ID, []string{"milo-rivers", "noor-hale", "head-admin", "ines-moreau", "gone-person"})
	if err != nil || result.Group != "Field team" {
		t.Fatalf("BulkGroup = %+v, %v", result, err)
	}
	want := map[string]Reason{"milo-rivers": ReasonUnchanged, "noor-hale": "", "head-admin": ReasonAdministrator, "ines-moreau": ReasonDeleting, "gone-person": ReasonGone}
	for _, outcome := range result.Outcomes {
		if outcome.Reason != want[outcome.UserID] || outcome.Changed != (outcome.UserID == "noor-hale") {
			t.Errorf("%s: %+v", outcome.UserID, outcome)
		}
	}
	if result.Changed() != 1 {
		t.Fatalf("changed = %d", result.Changed())
	}
	var records int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'group.members_added'`).Scan(&records); err != nil || records != 2 {
		t.Fatalf("addition records = %d, %v", records, err)
	}

	removed, err := service.BulkGroup(ctx, actor, BulkRemoveFromGroup, field.ID, []string{"milo-rivers", "noor-hale"})
	if err != nil || removed.Changed() != 2 {
		t.Fatalf("remove = %+v, %v", removed, err)
	}
	// Nobody it applies to still names the group.
	nobody, err := service.BulkGroup(ctx, actor, BulkRemoveFromGroup, field.ID, []string{"head-admin"})
	if err != nil || nobody.Changed() != 0 || nobody.Group != "Field team" {
		t.Fatalf("remove nobody eligible = %+v, %v", nobody, err)
	}

	for _, test := range []struct {
		name string
		err  func() error
		want Code
	}{
		{"no group", func() error {
			_, err := service.BulkGroup(ctx, actor, BulkAddToGroup, " ", []string{"noor-hale"})
			return err
		}, CodeInvalid},
		{"missing group", func() error {
			_, err := service.BulkGroup(ctx, actor, BulkAddToGroup, "no-such-group", []string{"noor-hale"})
			return err
		}, CodeUnavailable},
		{"group change without its group", func() error { _, err := service.Bulk(ctx, actor, BulkAddToGroup, []string{"noor-hale"}); return err }, CodeInvalid},
		{"not a group change", func() error {
			_, err := service.BulkGroup(ctx, actor, BulkDisable, field.ID, []string{"noor-hale"})
			return err
		}, CodeInvalid},
	} {
		if err := test.err(); CodeOf(err) != test.want {
			t.Errorf("%s: %v (%s), want %s", test.name, err, CodeOf(err), test.want)
		}
	}
}

// A long change to a group's members goes in batches recorded under one
// correlation, can be stopped between them, and is tried as a whole first:
// one that would take a way to sign in from people is refused before
// anyone is changed.
func TestBulkGroupLongTriesFirstThenGoesInBatches(t *testing.T) {
	service, db, actor := newTestService(t, nil)
	ctx := t.Context()
	ids := make([]string, 450)
	for i := range ids {
		ids[i] = fmt.Sprintf("crowd-%03d", i)
		addPerson(t, db, ids[i], auth.UserStatusActive, true)
	}
	field, err := service.CreateGroup(ctx, actor, "Field team", "")
	if err != nil {
		t.Fatal(err)
	}
	var reports []int
	result, err := service.BulkGroupLong(ctx, actor, BulkAddToGroup, field.ID, append(ids, "gone-person"), LongBulk{Progress: func(done, _ int) { reports = append(reports, done) }})
	if err != nil {
		t.Fatal(err)
	}
	if result.Changed() != len(ids) || result.Group != "Field team" || result.Stopped != nil || result.Outcomes[len(ids)].Reason != ReasonGone || reports[len(reports)-1] != len(ids)+1 {
		t.Fatalf("BulkGroupLong = changed %d, group %q, stopped %v, last %+v, reports %v", result.Changed(), result.Group, result.Stopped, result.Outcomes[len(ids)], reports)
	}
	var batches, correlations int
	if err := db.Read().QueryRow(`SELECT COUNT(*), COUNT(DISTINCT correlation_id) FROM audit_events WHERE action = 'group.members_added' AND correlation_id = ?`, result.Correlation).Scan(&batches, &correlations); err != nil || batches != 3 || correlations != 1 {
		t.Fatalf("batches %d under %d correlations, %v", batches, correlations, err)
	}

	// Stopped after the first batch, the rest stay in.
	stopCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	removed, err := service.BulkGroupLong(stopCtx, actor, BulkRemoveFromGroup, field.ID, ids, LongBulk{Progress: func(done, _ int) {
		if done == MaxBulkPeople {
			cancel()
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if removed.Changed() != MaxBulkPeople || removed.Outcomes[MaxBulkPeople].Reason != ReasonStopped || removed.Outcomes[len(ids)-1].Reason != ReasonStopped {
		t.Fatalf("stopped removal = changed %d, %+v", removed.Changed(), removed.Outcomes[MaxBulkPeople])
	}

	// A group whose policy allows passkeys only would take their password.
	passkeys, err := service.CreatePolicy(ctx, actor, "Passkeys only", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := policy.SignInMethods.Encode([]string{policy.SignInPasskey})
	if err != nil {
		t.Fatal(err)
	}
	if passkeys, err = service.SetPolicyValues(ctx, actor, passkeys.ID, passkeys.Version, []policy.ValueChange{{Key: policy.SignInMethods.Key, JSON: raw}}, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{}); err != nil {
		t.Fatal(err)
	}
	crew, err := service.CreateGroup(ctx, actor, "Passkey crew", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AssignPolicy(ctx, actor, passkeys.ID, []policy.Target{{Kind: policy.TargetGroup, ID: crew.ID}}, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{Confirmed: true}, auth.PolicyImpactChoice{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.TryBulkGroup(ctx, actor, BulkAddToGroup, crew.ID, ids); CodeOf(err) != CodeSignInMethods {
		t.Fatalf("trying a change that takes passwords = %v", err)
	}
	if _, err := service.BulkGroupLong(ctx, actor, BulkAddToGroup, crew.ID, ids, LongBulk{}); CodeOf(err) != CodeSignInMethods {
		t.Fatalf("a long change that takes passwords = %v", err)
	}
	var members int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM directory_group_members WHERE group_id = ?`, crew.ID).Scan(&members); err != nil || members != 0 {
		t.Fatalf("members after a refused change = %d, %v", members, err)
	}
	// Trying a change that would go through leaves it unmade too.
	if _, err := service.TryBulkGroup(ctx, actor, BulkRemoveFromGroup, field.ID, ids); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM directory_group_members WHERE group_id = ?`, field.ID).Scan(&members); err != nil || members != len(ids)-MaxBulkPeople {
		t.Fatalf("members after trying a removal = %d, %v", members, err)
	}
}
