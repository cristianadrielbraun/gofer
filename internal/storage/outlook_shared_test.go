package storage

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOutlookSharedMailboxMessageIsolation(t *testing.T) {
	ctx := t.Context()
	db := newContactsTestDB(t)
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,email_address) VALUES('a','default','outlook','alex@example.com')`); err != nil {
		t.Fatal(err)
	}
	const box = "sales@example.com"
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "a", []string{box}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "personal", AccountID: "a", RemoteID: "Inbox", ProviderRemoteID: "f", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "shared", AccountID: "a", RemoteID: "sales/Inbox", ProviderRemoteID: "sales@example.com:f", Name: "Inbox", Role: "custom", SharedMailbox: box, SharedRole: "inbox", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{
		{AccountID: "a", FolderID: "personal", ProviderMessageID: "m", InternetMessageID: "<one@example.com>", Subject: "Personal"},
		{AccountID: "a", FolderID: "shared", ProviderMessageID: "sales@example.com:m", InternetMessageID: "<one@example.com>", Subject: "Shared"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetIdleFoldersAll(ctx, "default", map[string][]string{"a": {"personal", "shared"}}); err != nil {
		t.Fatal(err)
	}
	if idle := db.GetIdleFolderIDsForAccount(ctx, "default", "a"); idle["shared"] || !idle["personal"] {
		t.Errorf("IDLE selection: %v", idle)
	}
	if _, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{{AccountID: "a", FolderID: "shared", ProviderMessageID: "m", InternetMessageID: "<one@example.com>"}}); err == nil {
		t.Error("shared sync overwrote personal message through an unscoped ID")
	}
	if ids["m"] == ids["sales@example.com:m"] {
		t.Fatal("copies with the same Message-ID shared a row")
	}
	if err := db.MoveMessageAndQueue(ctx, ids["sales@example.com:m"], "shared", "personal"); err == nil {
		t.Fatal("queued move between mailboxes")
	}

	// A reference points to the parent in the same mailbox, including
	// when either copy of the parent arrives after its reply.
	if err := db.SetSetting(ctx, "default", "ui_settings", `{"subject_threading":"true"}`); err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct{ id, parent string }{{"reply", "one"}, {"early", "later"}, {"later", ""}, {"topic", ""}} {
		for _, folder := range []string{"personal", "shared"} {
			remote := pair.id
			if folder == "shared" {
				remote = box + ":" + remote
			}
			msg := ProviderSyncMessage{AccountID: "a", FolderID: folder, ProviderMessageID: remote, InternetMessageID: "<" + pair.id + "@example.com>", FromEmail: "customer@example.com", Subject: pair.id}
			if pair.parent != "" {
				msg.InReplyTo = "<" + pair.parent + "@example.com>"
			}
			if _, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{msg}); err != nil {
				t.Fatal(err)
			}
		}
		var mixed int
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM messages p JOIN messages s ON p.thread_id=s.thread_id WHERE p.graph_mailbox='' AND s.graph_mailbox=?`, box).Scan(&mixed); err != nil || mixed != 0 {
			t.Errorf("%s crossed mailboxes in %d thread links: %v", pair.id, mixed, err)
		}
	}
	var linked int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM messages c JOIN messages p ON c.thread_parent_id=p.id AND p.graph_mailbox=c.graph_mailbox AND c.in_reply_to=p.message_id_normalized`).Scan(&linked); err != nil || linked != 4 {
		t.Errorf("got %d correct reply links, want 4: %v", linked, err)
	}
}

func TestOutlookSharedDraftPublication(t *testing.T) {
	ctx := t.Context()
	db, _ := seedUserLabelTest(t, "outlook")
	const key = "<draft@mail.test>"
	const box = "sales@mail.test"
	if _, err := db.SyncSharedMailboxes(ctx, "acc", []string{box}, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`INSERT INTO folders(id,account_id,remote_id,provider_remote_id,name,role,shared_mailbox,shared_role) VALUES
		('drafts','acc','drafts','drafts','Drafts','drafts','',''),
		('sales','acc','sales/Drafts','sales@mail.test:d','Drafts','custom','sales@mail.test','drafts')`); err != nil {
		t.Fatal(err)
	}
	draft := DraftMessageInput{AccountID: "acc", FolderID: "sales", InternetMessageID: key, FromEmail: box}
	publish := func() (int64, error) {
		return db.PublishDraft(ctx, draft, func(id int64) (DraftPublication, error) {
			return DraftPublication{ProviderSync: &QueueUserProviderDraftInput{State: UserProviderDraftState{AccountID: "acc", DraftKey: key, FolderID: draft.FolderID, Provider: "outlook", MailboxSubject: "subject"}, RevisionToken: "rev", MIMEData: []byte("mime"), MessageDate: time.Now()}}, nil
		})
	}
	id, err := publish()
	if err != nil {
		t.Fatal(err)
	}
	if op := claimUserProviderDraft(t, db); op.State.FolderID != "sales" || op.State.LocalMessageID != id {
		t.Fatal(op)
	}
	draft.FromEmail = "alex@mail.test"
	if _, err := publish(); err == nil {
		t.Fatal("personal sender accepted for a shared draft")
	}
	draft.FolderID = "drafts"
	if _, err := db.SaveDraftMessage(ctx, draft); err == nil {
		t.Fatal("draft silently switched mailboxes")
	}
	if _, err := db.Write().Exec(`INSERT INTO messages(account_id,internet_message_id) VALUES('acc','<draft@mail.test>');
		INSERT INTO message_folder_state(message_id,folder_id,is_draft) VALUES(last_insert_rowid(),'drafts',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetDraftProviderInfoInternal(ctx, "acc", key); err == nil {
		t.Error("resolved ambiguous draft")
	}
	if _, err := db.DeleteDraftMessage(ctx, "acc", key); err == nil {
		t.Error("deleted ambiguous draft")
	}
	if _, err := db.DiscardIMAPDraft(ctx, "acc", key); err == nil {
		t.Error("discarded ambiguous draft")
	}
}

func TestOutlookSharedSenderRequiresVerifiedMailbox(t *testing.T) {
	ctx := t.Context()
	db := newContactsTestDB(t)
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address) VALUES('a','default','outlook','subject','alex@example.com')`); err != nil {
		t.Fatal(err)
	}
	const box = "sales@example.com"
	if err := db.PresetSharedMailboxes(ctx, "a", map[string]bool{box: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.OutlookSenderMailbox(ctx, "a", box); err == nil {
		t.Error("unverified imported sender was accepted")
	}
	if _, err := db.SyncSharedMailboxes(ctx, "a", []string{box}, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`INSERT INTO folders(id,account_id,name,remote_id,role,shared_mailbox,shared_role) VALUES
		('sent','a','Sent','Sent','sent','',''),
		('one','a','One','one','custom','sales@example.com','sent'),
		('two','a','Two','two','custom','sales@example.com','sent')`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SentFolderFor(ctx, "a", box); err == nil {
		t.Error("ambiguous shared Sent accepted")
	}
	for _, id := range []string{box + ":", "personal", "help@example.com:f", box + ":f"} {
		if _, err := db.Write().Exec(`UPDATE folders SET provider_remote_id=? WHERE id='one'`, id); err != nil {
			t.Fatal(err)
		}
		_, err := db.ManagedFolderForUser(ctx, "default", "one")
		if (err == nil) != (id == box+":f") {
			t.Errorf("shared folder identity %q: %v", id, err)
		}
	}
	if err := db.RevokeOutlookMailbox(ctx, "a", box); err != nil {
		t.Fatal(err)
	}
	if folder, _, err := db.SentFolderFor(ctx, "a", box); err == nil || folder != "" {
		t.Error("revoked sender fell back to personal Sent")
	}
	if _, err := db.ManagedFolderForUser(ctx, "default", "one"); err == nil {
		t.Error("could manage a revoked shared folder")
	}
	if _, err := db.Write().Exec(`DELETE FROM shared_mailboxes WHERE account_id='a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.OutlookSenderMailbox(ctx, "a", box); err == nil {
		t.Error("missing shared mailbox fell back to the signed-in user")
	}
}

// A reply finds the message it answers by the ID its recipients have and by
// the one Gofer submitted, in the mailbox it is sent from first, and never in
// a shared mailbox that is turned off.
func TestComposeParentsByEitherMessageID(t *testing.T) {
	ctx := t.Context()
	db := newContactsTestDB(t)
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,email_address) VALUES('a','default','outlook','alex@example.com')`); err != nil {
		t.Fatal(err)
	}
	const box = "sales@example.com"
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "a", []string{box}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "personal", AccountID: "a", RemoteID: "Sent", ProviderRemoteID: "f", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "shared", AccountID: "a", RemoteID: "sales/Sent", ProviderRemoteID: box + ":f", Name: "Sent", Role: "custom", SharedMailbox: box, SharedRole: "sent", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{
		{AccountID: "a", FolderID: "personal", ProviderMessageID: "m", InternetMessageID: "<submitted@example.com>", Subject: "Personal"},
		{AccountID: "a", FolderID: "shared", ProviderMessageID: box + ":m", InternetMessageID: "<submitted@example.com>", Subject: "Shared"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE messages SET message_id_normalized='renamed@example.net'`); err != nil {
		t.Fatal(err)
	}
	personal, shared := ComposeParent{"Personal", "renamed@example.net"}, ComposeParent{"Shared", "renamed@example.net"}
	check := func(from string, want ...ComposeParent) {
		t.Helper()
		for _, id := range []string{"renamed@example.net", "submitted@example.com"} {
			if got, err := db.ComposeParents(ctx, "a", id, from); err != nil || !slices.Equal(got, want) {
				t.Errorf("parents of a reply from %s to %s = %v, %v; want %v", from, id, got, err, want)
			}
		}
	}
	check("alex@example.com", personal, shared)
	check(box, shared, personal)
	if err := db.SetSharedMailboxEnabled(ctx, "a", box, false); err != nil {
		t.Fatal(err)
	}
	check(box, personal)
}

// Every send and every save of a reply's draft looks its parent up, so that
// must not read all of the account's mail.
func TestComposeParentLookupsUseIndexes(t *testing.T) {
	db := newContactsTestDB(t)
	for query, column := range map[string]string{composeParentsByProviderID: "message_id_normalized", composeParentsBySubmittedID: "internet_message_id"} {
		rows, err := db.Read().Query(`EXPLAIN QUERY PLAN `+query, "a", "parent@example.com", sharedMailboxNotYetSeen, "alex@example.com")
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		if text := strings.Join(plan, "\n"); !strings.Contains(text, "(account_id=? AND "+column+"=?)") {
			t.Errorf("query plan for\n%s\n%s", query, text)
		}
	}
}

func TestOutlookSharedTopFolderNames(t *testing.T) {
	db := newContactsTestDB(t)
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,email_address) VALUES('a','default','outlook','alex@example.com');
 INSERT INTO folders(id,account_id,name,remote_id,shared_mailbox) VALUES ('one','a','Quotes','q','sales@example.com'),('two','a','Work','w','help@example.com'),('three','a','Other','o','sales@example.com')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "two", "three"} {
		if taken, err := db.FolderNameTaken(t.Context(), "a", "", "Quotes", id); err != nil || taken != (id == "three") {
			t.Errorf("id %q taken=%v %v", id, taken, err)
		}
	}
}

func TestOutlookSharedDraftRechecksDestination(t *testing.T) {
	ctx := t.Context()
	db, _ := seedUserLabelTest(t, "outlook")
	const key = "<switch@example.com>"
	const box = "sales@example.com"
	if _, err := db.SyncSharedMailboxes(ctx, "acc", []string{box}, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`INSERT INTO folders(id,account_id,remote_id,provider_remote_id,name,role,shared_mailbox,shared_role) VALUES
		('drafts','acc','drafts','drafts','Drafts','drafts','',''),
		('sales','acc','sales/Drafts','sales@example.com:d','Drafts','custom','sales@example.com','drafts')`); err != nil {
		t.Fatal(err)
	}
	draft := DraftMessageInput{AccountID: "acc", FolderID: "drafts", InternetMessageID: key, FromEmail: "alex@example.com"}
	if _, err := db.SaveDraftMessage(ctx, draft); err != nil {
		t.Fatal(err)
	}
	before, err := db.GetDraftProviderInfoInternal(ctx, "acc", key)
	if err != nil || before == nil {
		t.Fatal("missing source draft", err)
	}
	draft.MoveFrom, draft.FolderID, draft.FromEmail = before, "sales", box
	if err := db.CheckOutlookDraftReplacement(ctx, draft); err != nil {
		t.Fatal(err)
	}
	// The user reconnects for personal mail only during the provider request.
	if _, err := db.MarkOutlookConsentMissing(ctx, "acc"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishDraft(ctx, draft, func(id int64) (DraftPublication, error) {
		t.Error("staged a shared draft after the grant was withdrawn")
		return DraftPublication{}, nil
	}); err == nil {
		t.Error("published without shared access")
	}
	if after, err := db.GetDraftProviderInfoInternal(ctx, "acc", key); err != nil || after == nil || after.MessageID != before.MessageID || after.FolderID != "drafts" {
		t.Error("lost original draft", err)
	}
}

// A window that is behind a save in Gofer or Outlook doesn't move the draft to
// another mailbox: not in what is checked before Outlook gets a copy, and not
// when the save came after that. A sync alone is no other save.
func TestOutlookSharedMoveKeepsANewerSave(t *testing.T) {
	ctx := t.Context()
	const key = "<switch@example.com>"
	const box = "sales@example.com"
	stage := func(revision string) func(int64) (DraftPublication, error) {
		return func(int64) (DraftPublication, error) {
			return DraftPublication{ProviderSync: &QueueUserProviderDraftInput{State: UserProviderDraftState{AccountID: "acc", DraftKey: key, FolderID: "drafts", Provider: "outlook", MailboxSubject: "subject"}, RevisionToken: revision, MIMEData: []byte("mime"), MessageDate: time.Now()}}, nil
		}
	}
	for _, tc := range []struct {
		name string
		save func(*DB, DraftMessageInput) error
	}{
		{"local version", func(db *DB, draft DraftMessageInput) error {
			_, err := db.SaveDraftMessage(ctx, draft)
			return err
		}},
		{"provider revision", func(db *DB, draft DraftMessageInput) error {
			_, err := db.PublishDraft(ctx, draft, stage(draft.Subject))
			return err
		}},
		{"edited in Outlook", func(db *DB, draft DraftMessageInput) error {
			// Outlook edits the same copy. Neither save has a Gofer revision.
			_, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{{
				AccountID: draft.AccountID, FolderID: draft.FolderID, ProviderMessageID: "outlook-draft",
				InternetMessageID: key, IsDraft: true, FromEmail: draft.FromEmail,
				Subject: draft.Subject, DateReceived: draft.Date.Truncate(time.Second),
			}})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := seedUserLabelTest(t, "outlook")
			if _, err := db.SyncSharedMailboxes(ctx, "acc", []string{box}, false, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Write().Exec(`INSERT INTO folders(id,account_id,remote_id,provider_remote_id,name,role,shared_mailbox,shared_role) VALUES
				('drafts','acc','drafts','drafts','Drafts','drafts','',''),
				('sales','acc','sales/Drafts','sales@example.com:d','Drafts','custom','sales@example.com','drafts')`); err != nil {
				t.Fatal(err)
			}
			day := time.Date(2026, 1, 2, 12, 0, 0, 5000, time.UTC)
			draft := DraftMessageInput{AccountID: "acc", FolderID: "drafts", InternetMessageID: key, FromEmail: "alex@example.com", Subject: "Lunch", Date: day}
			if err := tc.save(db, draft); err != nil {
				t.Fatal(err)
			}
			before, err := db.GetDraftProviderInfoInternal(ctx, "acc", key)
			if err != nil || before == nil {
				t.Fatalf("draft = %+v, %v", before, err)
			}
			opened, err := db.DraftVersion(ctx, "acc", key, before.MessageID)
			if err != nil {
				t.Fatal(err)
			}
			move := draft
			move.MoveFrom, move.FolderID, move.FromEmail, move.EditedVersion = before, "sales", box, opened.Token
			// A draft saved in Gofer gets Outlook's time on its first sync.
			if !providerDate(opened.SavedAt) {
				if _, err := db.Write().Exec(`UPDATE messages SET date_received='2026-01-02 12:00:03' WHERE id=?`, before.MessageID); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.CheckOutlookDraftReplacement(ctx, move); err != nil {
				t.Fatalf("refused after a sync: %v", err)
			}
			if !opened.Provider {
				missing := move
				missing.EditedVersion = ProviderDraftVersion(before.MessageID, day, "missing-copy")
				if err := db.CheckOutlookDraftReplacement(ctx, missing); !errors.Is(err, ErrMessageMutationSuperseded) {
					t.Errorf("allowed a move after losing the editor's copy ID: %v", err)
				}
			}

			draft.Subject, draft.Date = "Dinner", day.Add(time.Minute)
			if err := tc.save(db, draft); err != nil {
				t.Fatal(err)
			}
			if err := db.CheckOutlookDraftReplacement(ctx, move); !errors.Is(err, ErrMessageMutationSuperseded) {
				t.Errorf("check before the copy = %v", err)
			}
			if _, err := db.PublishDraft(ctx, move, func(int64) (DraftPublication, error) {
				t.Error("staged the older version")
				return DraftPublication{}, nil
			}); !errors.Is(err, ErrMessageMutationSuperseded) {
				t.Errorf("publication = %v", err)
			}
			after, err := db.GetDraftProviderInfoInternal(ctx, "acc", key)
			if err != nil || after == nil || after.FolderID != "drafts" {
				t.Fatalf("draft = %+v, %v", after, err)
			}
			var subject string
			if err := db.Read().QueryRow(`SELECT subject FROM messages WHERE id=?`, after.MessageID).Scan(&subject); err != nil || subject != "Dinner" {
				t.Fatalf("subject = %q, %v", subject, err)
			}
			move.EditedVersion = ""
			if err := db.CheckOutlookDraftReplacement(ctx, move); err != nil {
				t.Errorf("refused an editor that names no version: %v", err)
			}
		})
	}
}
