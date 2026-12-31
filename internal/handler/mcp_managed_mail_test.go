package handler

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A managed Gofer's MCP tools read and change the caller's own store: the
// caller's mail is there, and another user's IDs find nothing.

// managedMCPMailbox is what seedMailbox put in a user's own store.
type managedMCPMailbox struct {
	accountID, inboxID, draftID string
	// messageIDs are the inbox's messages, oldest first, as tools take them.
	messageIDs []string
}

// inStore runs fn on userID's own store.
func (f *managedMCPFixture) inStore(t *testing.T, userID string, fn func(*storage.DB) error) {
	t.Helper()
	if err := f.h.ownedMailbox.withUserDB(t.Context(), userID, fn); err != nil {
		t.Fatal(err)
	}
}

// seedMailbox gives the session's user, prefix, an account at address with
// an inbox holding one synced message per subject (the first with its body
// downloaded) and a draft, all in the user's own store. Every ID it makes starts with prefix, but message IDs, which
// each store numbers from 1.
func (f *managedMCPFixture) seedMailbox(t *testing.T, userID, prefix, address string, subjects ...string) managedMCPMailbox {
	t.Helper()
	ctx := t.Context()
	account, err := f.accounts.CreateAccount(ctx, userID, &models.CreateAccountRequest{Provider: "imap", EmailAddress: address, DisplayName: prefix,
		IMAPHost: "imap.example.invalid", SMTPHost: "smtp.example.invalid", Username: address, Password: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	m := managedMCPMailbox{accountID: account.ID, inboxID: prefix + "-inbox", draftID: "<" + prefix + "-draft@example.com>"}
	f.inStore(t, userID, func(db *storage.DB) error {
		if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
			{ID: m.inboxID, AccountID: account.ID, RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true,
				CountsKnown: true, TotalCount: len(subjects), UnreadCount: len(subjects)},
			{ID: prefix + "-drafts", AccountID: account.ID, RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
		}); err != nil {
			return err
		}
		received := time.Date(2026, 11, 27, 9, 30, 0, 0, time.UTC)
		for i, subject := range subjects {
			internetID := "<" + prefix + "-" + strconv.Itoa(i) + "@example.com>"
			if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{{AccountID: account.ID, FolderID: m.inboxID, RemoteUID: uint32(i + 1),
				MessageID: internetID, Subject: subject, FromName: "Alex", FromEmail: "alex@example.com", DateSent: received.Add(time.Duration(i) * time.Hour),
				Snippet: subject + " preview", ToRecipients: []storage.Recipient{{Email: address}}}}); err != nil {
				return err
			}
			id, err := db.GetMessageLocalIDByInternetIDInternal(ctx, account.ID, internetID)
			if err != nil {
				return err
			}
			m.messageIDs = append(m.messageIDs, strconv.FormatInt(id, 10))
			if i == 0 {
				path, err := f.h.ownedMailbox.blobStore.StoreBodyText(ctx, account.ID, id, []byte("Shall we try the new place on Friday at noon?"))
				if err != nil {
					return err
				}
				if err := db.UpdateMessageBodyInternal(ctx, id, path, "", "", subject+" preview", 0); err != nil {
					return err
				}
			}
		}
		if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: account.ID, FolderID: prefix + "-drafts", InternetMessageID: m.draftID,
			FromEmail: address, Subject: "Notes for Friday", ToRecipients: []storage.Recipient{{Email: "blake@example.com"}}}); err != nil {
			return err
		}
		return nil
	})
	return m
}

func TestManagedMCPReadsTheUsersMail(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?", "Re: the report")
	lunch := mailbox.messageIDs[0]

	folders, result := mcpCall[mcpListFoldersOut](t, alex, "list_folders", nil)
	found := false
	for _, folder := range folders.Folders {
		found = found || (folder.ID == mailbox.inboxID && folder.AccountID == mailbox.accountID)
	}
	if result.IsError || !found {
		t.Fatalf("list_folders = %+v (%s)", folders, mcpResultText(result))
	}

	page, result := mcpCall[mcpMessagePage](t, alex, "list_messages", map[string]any{"folder_id": mailbox.inboxID, "by_message": true})
	if result.IsError || !managedMCPPageHas(page, lunch, "Lunch on Friday?") {
		t.Fatalf("list_messages = %+v (%s)", page, mcpResultText(result))
	}

	message, result := mcpCall[mcpMessage](t, alex, "read_message", map[string]any{"message_id": lunch})
	if result.IsError || message.Subject != "Lunch on Friday?" || message.From.Email != "alex@example.com" || !strings.Contains(message.Body, "new place on Friday") {
		t.Fatalf("read_message = %+v (%s)", message, mcpResultText(result))
	}
	// A body not downloaded yet is downloaded into Alex's store, as the
	// reading pane does. The server does not exist, so the tool says the
	// download failed.
	_, result = mcpCall[mcpMessage](t, alex, "read_message", map[string]any{"message_id": mailbox.messageIDs[1]})
	if !result.IsError || !strings.Contains(mcpResultText(result), "couldn't be downloaded from the mail server") {
		t.Fatalf("read_message without a body: %s", mcpResultText(result))
	}

	page, result = mcpCall[mcpMessagePage](t, alex, "search_messages", map[string]any{"query": "lunch"})
	if result.IsError || !managedMCPPageHas(page, lunch, "Lunch on Friday?") {
		t.Fatalf("search_messages = %+v (%s)", page, mcpResultText(result))
	}

	unread, result := mcpCall[mcpUnreadOut](t, alex, "get_unread_summary", nil)
	if result.IsError || unread.Unread != 2 || len(unread.Accounts) != 1 || unread.Accounts[0].AccountID != mailbox.accountID {
		t.Fatalf("get_unread_summary = %+v (%s)", unread, mcpResultText(result))
	}
}

func managedMCPPageHas(page mcpMessagePage, id, subject string) bool {
	for _, m := range page.Messages {
		if m.ID == id && m.Subject == subject && m.From.Email == "alex@example.com" {
			return true
		}
	}
	return false
}

// Sam, given Alex's IDs, gets the answer an ID that exists nowhere gets, and
// Alex's mail and draft stay as they were. Sam has a mailbox of their own,
// so their store is open and numbers its messages from 1 too: their message
// and draft are 1 and 2, and Alex's third message, 3, is not in it.
func TestManagedMCPToolsCannotReachAnotherUsersMail(t *testing.T) {
	f := newManagedMCPFixture(t)
	sam := f.session(t, managedMCPSam)
	theirs := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?", "Re: the report", "Tickets")
	f.seedMailbox(t, managedMCPSam, "sam", "sam@example.org", "Quarterly numbers")
	message := theirs.messageIDs[2]

	answer := func(tool string, args map[string]any, ids ...string) string {
		t.Helper()
		_, result := mcpCall[map[string]any](t, sam, tool, args)
		text := mcpResultText(result)
		for _, id := range ids {
			text = strings.ReplaceAll(text, id, "ID")
		}
		return strconv.FormatBool(result.IsError) + " " + text
	}
	for _, tc := range []struct {
		tool         string
		theirs, none map[string]any
		ids          []string
	}{
		{"read_message", map[string]any{"message_id": message}, map[string]any{"message_id": "987654"}, []string{message, "987654"}},
		{"list_messages", map[string]any{"folder_id": theirs.inboxID}, map[string]any{"folder_id": "no-such-folder"}, []string{theirs.inboxID, "no-such-folder"}},
		{"list_folders", map[string]any{"account_id": theirs.accountID}, map[string]any{"account_id": "no-such-account"}, []string{theirs.accountID, "no-such-account"}},
		{"tag_messages", map[string]any{"message_ids": []string{message}, "tag": "Travel"}, map[string]any{"message_ids": []string{"987654"}, "tag": "Travel"}, []string{message, "987654"}},
		{"delete_messages", toTrash(message), toTrash("987654"), []string{message, "987654"}},
		{"delete_messages_for_good", forGood(message, "Lunch"), forGood("987654", "Lunch"), []string{message, "987654"}},
		{"mark_messages", map[string]any{"message_ids": []string{message}, "read": true, "starred": true}, map[string]any{"message_ids": []string{"987654"}, "read": true, "starred": true}, []string{message, "987654"}},
		{"reply_to_message", map[string]any{"message_id": message, "recipients": []string{"alex@example.com"}, "body": "Sure.", "draft_only": true}, map[string]any{"message_id": "987654", "recipients": []string{"alex@example.com"}, "body": "Sure.", "draft_only": true}, []string{message, "987654"}},
		{"discard_draft", map[string]any{"account_id": theirs.accountID, "draft_id": theirs.draftID, "subject": "Notes for Friday", "account": "me@example.org"}, map[string]any{"account_id": "no-such-account", "draft_id": "<none@example.com>", "subject": "Notes for Friday", "account": "me@example.org"}, []string{theirs.accountID, theirs.draftID, "no-such-account", "<none@example.com>"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			got, want := answer(tc.tool, tc.theirs, tc.ids...), answer(tc.tool, tc.none, tc.ids...)
			if got != want || !strings.HasPrefix(got, "true ") {
				t.Errorf("with Alex's IDs: %s\nwith IDs that exist nowhere: %s", got, want)
			}
		})
	}

	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		ctx := t.Context()
		email, err := db.GetEmailByIDForUser(ctx, message, managedMCPAlex)
		if err != nil || email == nil || email.IsRead || email.IsStarred || len(email.Labels) != 0 {
			t.Errorf("Alex's message is now %+v, %v", email, err)
		}
		id, _ := strconv.ParseInt(message, 10, 64)
		if copies, err := db.MessageCopiesForUser(ctx, id, managedMCPAlex); err != nil || len(copies) != 1 || copies[0].FolderID != theirs.inboxID {
			t.Errorf("Alex's message is now in %+v, %v", copies, err)
		}
		if id, err := db.GetMessageLocalIDByInternetIDInternal(ctx, theirs.accountID, theirs.draftID); err != nil || id == 0 {
			t.Errorf("Alex's draft is gone: %d, %v", id, err)
		}
		var sends int
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM outgoing_sends`).Scan(&sends); err != nil || sends != 0 {
			t.Errorf("%d sends queued in Alex's store, %v", sends, err)
		}
		return nil
	})
}

// Deleting works on the caller's own store: to Trash, then from Trash for good.
func TestManagedMCPDeletesTheUsersMail(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?", "Re: the report")
	lunch := mailbox.messageIDs[0]
	if _, result := mcpCall[mcpChangeOut](t, alex, "delete_messages", toTrash(lunch)); !result.IsError || !strings.Contains(mcpResultText(result), "no Trash: "+lunch) {
		t.Fatalf("delete_messages without a Trash: %s", mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		return db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{ID: "alex-trash", AccountID: mailbox.accountID, RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true}})
	})
	for _, step := range []struct {
		tool string
		args map[string]any
		left string
	}{
		{"delete_messages", toTrash(lunch), "alex-trash"},
		{"delete_messages_for_good", forGood(lunch, "Lunch on Friday?"), ""},
	} {
		if out, result := mcpCall[mcpChangeOut](t, alex, step.tool, step.args); result.IsError || out.Result["updated"] != 1.0 {
			t.Fatalf("%s: %s", step.tool, mcpResultText(result))
		}
		f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
			id, _ := strconv.ParseInt(lunch, 10, 64)
			copies, err := db.MessageCopiesForUser(t.Context(), id, managedMCPAlex)
			if len(copies) > 1 || (len(copies) == 0) != (step.left == "") || len(copies) == 1 && copies[0].FolderID != step.left {
				t.Errorf("after %s the message is in %+v", step.tool, copies)
			}
			return err
		})
	}
}

// The first calls of a user whose store was never opened, made at once,
// open it once and both answer.
func TestManagedMCPFirstCallsOfANewUserRace(t *testing.T) {
	f := newManagedMCPFixture(t)
	sessions := []*mcp.ClientSession{f.session(t, managedMCPAlex), f.session(t, managedMCPAlex)}
	var wg sync.WaitGroup
	for _, session := range sessions {
		wg.Go(func() {
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_folders"})
			if err != nil {
				t.Errorf("list_folders: %v", err)
			} else if result.IsError {
				t.Errorf("list_folders: %s", mcpResultText(result))
			}
		})
	}
	wg.Wait()
}

// How often mail is checked is the caller's own setting: it is saved in the
// caller's store, through the managed route, and another user keeps theirs.
func TestManagedMCPSyncIntervalIsTheUsersOwn(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex, sam := f.session(t, managedMCPAlex), f.session(t, managedMCPSam)
	before, result := mcpCall[mcpSettingsOut](t, sam, "get_settings", nil)
	if result.IsError || before.SyncMinutes == 17 {
		t.Fatalf("Sam's settings = %+v (%s)", before, mcpResultText(result))
	}
	out, result := mcpCall[mcpSettingsOut](t, alex, "update_settings", map[string]any{"sync_interval_minutes": 17})
	if result.IsError || out.SyncMinutes != 17 {
		t.Fatalf("update_settings = %+v (%s)", out, mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		if minutes := db.GetSyncInterval(t.Context(), managedMCPAlex); minutes != 17 {
			t.Errorf("Alex's store checks every %d minutes", minutes)
		}
		return nil
	})
	after, result := mcpCall[mcpSettingsOut](t, sam, "get_settings", nil)
	if result.IsError || after.SyncMinutes != before.SyncMinutes {
		t.Fatalf("Sam's interval went from %d to %d (%s)", before.SyncMinutes, after.SyncMinutes, mcpResultText(result))
	}
}

// A shared mailbox is turned on and named in its owner's store.
func TestManagedMCPChangesASharedMailboxInTheUsersStore(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org")
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		return db.PresetSharedMailboxes(t.Context(), mailbox.accountID, map[string]bool{"support@example.com": false})
	})
	if _, result := mcpCall[mcpAccount](t, alex, "set_shared_mailbox_enabled", map[string]any{"account_id": mailbox.accountID, "email": "support@example.com", "enabled": true}); result.IsError {
		t.Fatalf("set_shared_mailbox_enabled: %s", mcpResultText(result))
	}
	if _, result := mcpCall[mcpAccount](t, alex, "rename_shared_mailbox", map[string]any{"account_id": mailbox.accountID, "email": "support@example.com", "name": "Support desk"}); result.IsError {
		t.Fatalf("rename_shared_mailbox: %s", mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		shared, err := db.ListSharedMailboxes(t.Context(), mailbox.accountID)
		if err == nil && (len(shared) != 1 || !shared[0].Enabled || shared[0].CustomName != "Support desk") {
			t.Errorf("Alex's shared mailboxes are %+v", shared)
		}
		return err
	})
}
