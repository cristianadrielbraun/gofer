package handler

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A change to the rules made anywhere, not only on Mail security, stops the
// mailboxes it refuses and reconnects the ones it lets in again, at the
// worker's next check; nothing is checked again while nothing changed.
func TestMailRefusalsFollowEveryChangeToTheRules(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`UPDATE users SET status='active' WHERE id='bob'; UPDATE sessions SET step_up_at=CURRENT_TIMESTAMP,step_up_method='totp' WHERE user_id='administrator'`); err != nil {
		t.Fatal(err)
	}
	hosts := map[string][2]string{"alice": {"alice@example.com", "imap.mail.example.com"}, "bob": {"bob@example.com", "imap.elsewhere.test"}}
	for owner, mailbox := range hosts {
		if err := f.h.withUserDB(davTestContext(t), owner, func(db *storage.DB) error {
			_, err := db.Write().Exec(`UPDATE accounts SET provider='imap',email_address=?,imap_host=?,imap_port=993,imap_tls_mode='tls',smtp_host=?,smtp_port=465,smtp_tls_mode='tls'`, mailbox[0], mailbox[1], mailbox[1])
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	var stopped, restarted []string
	f.admin.mailRefusals.stop = func(id string) { stopped = append(stopped, id) }
	f.admin.mailRefusals.restart = func(_ context.Context, id string) error { restarted = append(restarted, id); return nil }
	check := func(wantStopped, wantRestarted []string) {
		t.Helper()
		stopped, restarted = nil, nil
		f.admin.checkMailRefusalsIfChanged(davTestContext(t))
		slices.Sort(stopped)
		slices.Sort(restarted)
		if !reflect.DeepEqual(stopped, wantStopped) || !reflect.DeepEqual(restarted, wantRestarted) {
			t.Fatalf("stopped %v and reconnected %v, want %v and %v", stopped, restarted, wantStopped, wantRestarted)
		}
	}
	alice, bob := f.accounts["alice"].ID, f.accounts["bob"].ID
	ctx := davTestContext(t)
	actor, session := "administrator", f.session.ID
	// The check shows on the Jobs page while it reads everyone's
	// mailboxes, and leaves it when it finishes cleanly.
	var published []models.AdminJob
	f.admin.jobs = newAdminJobs(func(job models.AdminJob) { published = append(published, job) })

	check(nil, nil)
	if len(published) != 0 {
		t.Fatalf("a check that read nobody's mailboxes was listed: %+v", published)
	}
	// The Default policy limits servers: Bob's mailbox is outside them.
	// Alice's contacts come from a CardDAV server on 127.0.0.1.
	for _, server := range []string{"*.example.com", "127.0.0.1"} {
		if _, err := f.manager.ChangeMailList(ctx, auth.MailListChange{Impact: auth.PolicyImpactChoice{Confirmed: true}, ActorUserID: actor, ActorSessionID: session, List: storage.MailAllowlistServer, Value: server, Op: auth.MailListAdd}); err != nil {
			t.Fatal(err)
		}
	}
	check([]string{bob}, nil)
	people, err := f.system.ListAdminWebmailUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(published) < 2 || published[0].Kind != models.AdminJobRefusalCheck || published[0].State != models.AdminJobRunning ||
		published[len(published)-1].State != models.AdminJobDone || published[len(published)-1].Done != len(people) || published[len(published)-1].Total != len(people) {
		t.Fatalf("the check's job = %+v", published)
	}
	if listed := f.admin.jobs.list(); len(listed) != 0 {
		t.Fatalf("a clean check stayed listed: %+v", listed)
	}
	check(nil, nil)

	// A policy for a group of Alice's limits her to another server; leaving
	// the group lets her in again.
	field, err := f.manager.CreateGroup(ctx, auth.CreateGroupOptions{ActorUserID: actor, ActorSessionID: session, Name: "Field team"})
	if err != nil {
		t.Fatal(err)
	}
	strict, err := f.manager.CreatePolicy(ctx, auth.CreatePolicyOptions{ActorUserID: actor, ActorSessionID: session, Name: "Strict"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.SetPolicyValues(ctx, auth.SetPolicyValuesOptions{Impact: auth.PolicyImpactChoice{Confirmed: true}, ActorUserID: actor, ActorSessionID: session, PolicyID: strict.ID, Version: strict.Version,
		Changes: []policy.ValueChange{{Key: policy.MailAllowedServers.Key, JSON: []byte(`["imap.other.test"]`)}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.AssignPolicy(ctx, auth.ChangePolicyAssignmentsOptions{Impact: auth.PolicyImpactChoice{Confirmed: true}, ActorUserID: actor, ActorSessionID: session, PolicyID: strict.ID, Targets: []policy.Target{{Kind: policy.TargetGroup, ID: field.ID}}}); err != nil {
		t.Fatal(err)
	}
	check(nil, nil)
	if _, err := f.manager.AddGroupMembers(ctx, auth.ChangeGroupMembersOptions{Impact: auth.PolicyImpactChoice{Confirmed: true}, ActorUserID: actor, ActorSessionID: session, GroupID: field.ID, UserIDs: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	check([]string{alice}, nil)
	if _, err := f.manager.RemoveGroupMembers(ctx, auth.ChangeGroupMembersOptions{Impact: auth.PolicyImpactChoice{Confirmed: true}, ActorUserID: actor, ActorSessionID: session, GroupID: field.ID, UserIDs: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	check(nil, []string{alice})

	// A policy setting every list to nothing lets Bob in again.
	exempt, err := f.manager.CreatePolicy(ctx, auth.CreatePolicyOptions{ActorUserID: actor, ActorSessionID: session, Name: "No limits"})
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range []string{storage.MailAllowlistServer, storage.MailAllowlistDomain, storage.MailAllowlistProvider} {
		if _, err := f.manager.ChangeMailList(ctx, auth.MailListChange{Impact: auth.PolicyImpactChoice{Confirmed: true}, ActorUserID: actor, ActorSessionID: session, PolicyID: exempt.ID, List: list, Op: auth.MailListSet}); err != nil {
			t.Fatal(err)
		}
	}
	bobOnly := auth.ChangePolicyAssignmentsOptions{Impact: auth.PolicyImpactChoice{Confirmed: true}, ActorUserID: actor, ActorSessionID: session, PolicyID: exempt.ID, Targets: []policy.Target{{Kind: policy.TargetUser, ID: "bob"}}}
	if _, err := f.manager.AssignPolicy(ctx, bobOnly); err != nil {
		t.Fatal(err)
	}
	check(nil, []string{bob})

	if _, err := f.manager.UnassignPolicy(ctx, bobOnly); err != nil {
		t.Fatal(err)
	}
	check([]string{bob}, nil)
}

// When someone's policies stop letting them use the proxies they saved, or
// let them again, the worker's next check reconnects their mailboxes, and
// nobody else's.
func TestOwnProxyChangesReconnectTheirOwners(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`UPDATE sessions SET step_up_at=CURRENT_TIMESTAMP,step_up_method='totp' WHERE user_id='administrator'`); err != nil {
		t.Fatal(err)
	}
	var reconnected []string
	f.admin.mailRefusals.reconnect = func(_ context.Context, owner string) { reconnected = append(reconnected, owner) }
	check := func(want ...string) {
		t.Helper()
		reconnected = nil
		f.admin.checkMailRefusalsIfChanged(davTestContext(t))
		if !slices.Equal(reconnected, want) {
			t.Fatalf("reconnected %v, want %v", reconnected, want)
		}
	}
	saveProxy := func(owner string) {
		t.Helper()
		if _, err := f.system.Write().Exec(`INSERT INTO outbound_proxies (id, name, type, host, port, owner_user_id) VALUES (?, 'Mine', 'socks5', 'proxy.example.test', 1080, ?)`, owner+"-proxy", owner); err != nil {
			t.Fatal(err)
		}
	}
	ctx := davTestContext(t)
	actor, session := "administrator", f.session.ID

	check()
	if err := f.system.SetPeopleMayAddOutboundProxies(ctx, true); err != nil {
		t.Fatal(err)
	}
	saveProxy("alice")
	check()

	// A policy of Alice's takes them away from her.
	noProxies, err := f.manager.CreatePolicy(ctx, auth.CreatePolicyOptions{ActorUserID: actor, ActorSessionID: session, Name: "No own proxies"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.SetPolicyValues(ctx, auth.SetPolicyValuesOptions{Impact: auth.PolicyImpactChoice{Confirmed: true}, ActorUserID: actor, ActorSessionID: session, PolicyID: noProxies.ID, Version: noProxies.Version,
		Changes: []policy.ValueChange{{Key: policy.OwnProxies.Key, JSON: []byte(`false`)}}}); err != nil {
		t.Fatal(err)
	}
	aliceOnly := auth.ChangePolicyAssignmentsOptions{ActorUserID: actor, ActorSessionID: session, PolicyID: noProxies.ID, Targets: []policy.Target{{Kind: policy.TargetUser, ID: "alice"}}, Impact: auth.PolicyImpactChoice{Confirmed: true}}
	if _, err := f.manager.AssignPolicy(ctx, aliceOnly); err != nil {
		t.Fatal(err)
	}
	check("alice")
	check()

	// Bob saves his first proxy, and the Default policy takes them away
	// from everyone before the next check: his mailboxes reconnect, and
	// Alice's, whose policy said no already, don't.
	saveProxy("bob")
	if err := f.system.SetPeopleMayAddOutboundProxies(ctx, false); err != nil {
		t.Fatal(err)
	}
	check("bob")

	// Taking Alice's policy away leaves her on the Default policy, still
	// without them; turning it on again gives them back to both.
	if _, err := f.manager.UnassignPolicy(ctx, aliceOnly); err != nil {
		t.Fatal(err)
	}
	check()
	if err := f.system.SetPeopleMayAddOutboundProxies(ctx, true); err != nil {
		t.Fatal(err)
	}
	check("alice", "bob")
}
