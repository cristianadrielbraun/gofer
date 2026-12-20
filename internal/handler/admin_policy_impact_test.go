package handler

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A policy change counts what it takes from the people it reaches, each
// from their own store: devices that stop getting notifications,
// subscriptions that stop refreshing, exports that pause, people checked
// less often or over a lower account limit, and choices a lock overrides.
// What people never used, or gain, isn't counted.
func TestPolicyChangesCountWhatTheyTakeFromEachPerson(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`UPDATE users SET status='active' WHERE id='bob'; UPDATE sessions SET step_up_at=CURRENT_TIMESTAMP,step_up_method='totp' WHERE user_id='administrator'`); err != nil {
		t.Fatal(err)
	}
	administrator, err := f.manager.GetUserByID(davTestContext(t), "administrator")
	if err != nil {
		t.Fatal(err)
	}
	ctx := auth.ContextWithUser(davTestContext(t), administrator)

	// Alice uses everything; Bob nothing of his own.
	if err := f.system.SaveWebPushSubscription(ctx, storage.WebPushSubscription{Endpoint: "https://push.example.test/alice", UserID: "alice", P256DH: "key", Auth: "secret", Revision: "0123456789abcdef0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	if err := f.h.withUserDB(ctx, "alice", func(db *storage.DB) error {
		if _, err := db.Write().Exec(`INSERT INTO calendar_sources (id, user_id, account_id, provider, remote_id, name) VALUES ('holidays', 'alice', ?, 'ics', 'https://calendar.example.test/holidays.ics', 'Holidays')`, f.accounts["alice"].ID); err != nil {
			return err
		}
		if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address, display_name, imap_host, keep_content) VALUES ('alice-second', 'alice', 'imap', 'alice@second.example.com', 'Second', 'imap.second.example.com', 'all')`); err != nil {
			return err
		}
		if err := db.SetSetting(ctx, "alice", "sync_interval_minutes", "2"); err != nil {
			return err
		}
		return db.SetSetting(ctx, "alice", "ui_settings", `{"language":"de","chosen_preferences":"language"}`)
	}); err != nil {
		t.Fatal(err)
	}
	f.h.StartMailExports(ctx)
	now := time.Now().UTC()
	if err := f.h.mailExports.save(&mailExportJob{mailJobInfo: mailJobInfo{ID: newMailJobID(), Owner: "alice", State: mailJobPaused, CreatedAt: now, UpdatedAt: now}, AccountName: "Work mail"}); err != nil {
		t.Fatal(err)
	}

	// losses are what the Default policy's changes would take, by kind.
	losses := func(changes ...policy.ValueChange) map[string]admin.PolicyLoss {
		t.Helper()
		current, err := policy.Get(ctx, f.system.Read(), policy.DefaultID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.manager.SetPolicyValues(ctx, auth.SetPolicyValuesOptions{
			ActorUserID: "administrator", ActorSessionID: f.session.ID, PolicyID: policy.DefaultID, Version: current.Version, Changes: changes,
		})
		var waiting *auth.PolicyImpactError
		if !errors.As(err, &waiting) {
			t.Fatalf("%v = %v, want it waiting", changes, err)
		}
		found, err := adminRuntimeHooks{f.admin}.PolicyLosses(ctx, waiting.Impact)
		if err != nil {
			t.Fatal(err)
		}
		byKind := map[string]admin.PolicyLoss{}
		for _, loss := range found {
			byKind[loss.What] = loss
		}
		return byKind
	}
	value := func(setting *policy.Setting, raw string, locked bool) policy.ValueChange {
		return policy.ValueChange{Key: setting.Key, JSON: json.RawMessage(raw), Locked: locked}
	}

	got := losses(
		value(policy.WebPush, `false`, false), value(policy.CalendarSubscriptions, `false`, false), value(policy.MailExport, `false`, false),
		value(policy.MinSyncInterval, `10`, false), value(policy.MailMaxAccounts, `1`, false), value(policy.Language, `"es"`, true),
		value(policy.MaxKeepContent, `"days:90"`, false),
	)
	for _, want := range []struct {
		what          string
		count, people int
		name          string
	}{
		{"push_stop", 1, 1, ""},
		{"subscriptions_stop", 1, 1, ""},
		{"exports_pause", 1, 1, "Work mail"},
		{"over_account_limit", 1, 1, ""},
		// Bob never chose an interval: Gofer's 5 minutes are slower now too.
		{"sync_slower", 2, 2, ""},
		{"choice_overridden", 1, 1, ""},
		// Only Alice's second account keeps more than the last 90 days.
		{"keep_less", 1, 1, "Second"},
	} {
		loss, ok := got[want.what]
		if !ok {
			t.Fatalf("no %s among %+v", want.what, got)
		}
		if loss.Count != want.count || loss.People != want.people || len(loss.Examples) == 0 || loss.Examples[0].Name != want.name || loss.Named != (want.name != "") {
			t.Fatalf("%s = %+v, want %d of %d people, first named %q", want.what, loss, want.count, want.people, want.name)
		}
		if loss.Examples[0].Username != "Alice.Current" {
			t.Fatalf("%s names %q first, want Alice", want.what, loss.Examples[0].Username)
		}
	}
	if len(got) != 7 {
		t.Fatalf("losses = %+v, want only the seven", got)
	}

	// A default people can still change takes nothing.
	if got := losses(value(policy.Language, `"es"`, false)); len(got) != 0 {
		t.Fatalf("changes that take nothing = %+v", got)
	}

	// A lock moved to another value overrides Alice's German only when
	// it moves away from it.
	apply := func(changes ...policy.ValueChange) {
		t.Helper()
		current, err := policy.Get(ctx, f.system.Read(), policy.DefaultID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.manager.SetPolicyValues(ctx, auth.SetPolicyValuesOptions{
			ActorUserID: "administrator", ActorSessionID: f.session.ID, PolicyID: policy.DefaultID, Version: current.Version, Changes: changes,
			Impact: auth.PolicyImpactChoice{Confirmed: true},
		}); err != nil {
			t.Fatal(err)
		}
	}
	apply(value(policy.Language, `"de"`, true))
	if loss, ok := losses(value(policy.Language, `"es"`, true))["choice_overridden"]; !ok || loss.Count != 1 || loss.Examples[0].UserID != "alice" {
		t.Fatalf("moving the lock from her German = %+v", loss)
	}
	apply(value(policy.Language, `"es"`, true))
	if got := losses(value(policy.Language, `"ro"`, true)); len(got) != 0 {
		t.Fatalf("moving a lock that already overrides her = %+v", got)
	}
}
