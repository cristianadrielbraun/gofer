package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpDeleteFixture is a token that organizes mail, and the store it changes.
type mcpDeleteFixture struct {
	h    *Handler
	db   *storage.DB
	call func(string, map[string]any) (map[string]any, bool, string)
	n    int
}

func newMCPDeleteFixture(t *testing.T, mailboxes ...string) *mcpDeleteFixture {
	t.Helper()
	h, db, _, call := mcpWriteSessionFor(t, mailboxes, MCPScopeMailOrganize)
	return &mcpDeleteFixture{h: h, db: db, call: call}
}

// save puts a synced message in every one of folders and returns its ID.
func (f *mcpDeleteFixture) save(t *testing.T, subject string, folders ...string) string {
	t.Helper()
	ctx := t.Context()
	f.n++
	internetID := fmt.Sprintf("<delete-%d@example.com>", f.n)
	accountID, err := f.db.GetFolderAccountID(ctx, folders[0])
	if err != nil {
		t.Fatal(err)
	}
	for i, folder := range folders {
		if err := f.db.UpsertSyncMessages(ctx, []storage.SyncMessage{{AccountID: accountID, FolderID: folder, RemoteUID: uint32(100*f.n + i),
			MessageID: internetID, Subject: subject, FromEmail: "alex@example.com", DateSent: time.Date(2026, 11, 27, 9, 30, f.n%60, 0, time.UTC)}}); err != nil {
			t.Fatal(err)
		}
	}
	id, err := f.db.GetMessageLocalIDByInternetIDInternal(ctx, accountID, internetID)
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10)
}

// where names, for each message, the folders that show it, in order.
func (f *mcpDeleteFixture) where(t *testing.T, ids ...string) []string {
	t.Helper()
	var out []string
	for _, id := range ids {
		var folders string
		if err := f.db.Read().QueryRowContext(t.Context(), `SELECT COALESCE(GROUP_CONCAT(folder_id), '') FROM (SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0 ORDER BY folder_id)`, id).Scan(&folders); err != nil {
			t.Fatal(err)
		}
		out = append(out, folders)
	}
	return out
}

// queued counts the changes of one kind waiting for the mail server.
func (f *mcpDeleteFixture) queued(t *testing.T, kind string) int {
	t.Helper()
	var n int
	if err := f.db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM message_mutations WHERE kind = ?`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *mcpDeleteFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.db.Write().ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// refused calls tool and checks that it fails saying each of says, and that
// no message moved and no change was queued.
func (f *mcpDeleteFixture) refused(t *testing.T, tool string, args map[string]any, says ...string) string {
	t.Helper()
	state := func() string {
		var folders string
		if err := f.db.Read().QueryRowContext(t.Context(), `SELECT COALESCE(GROUP_CONCAT(message_id || ':' || folder_id), '') FROM (SELECT * FROM message_folder_state WHERE is_deleted = 0 ORDER BY message_id, folder_id)`).Scan(&folders); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(folders, f.queued(t, storage.MessageMutationMove), f.queued(t, storage.MessageMutationDelete))
	}
	before := state()
	_, isErr, text := f.call(tool, args)
	if !isErr {
		t.Errorf("%s %v wasn't refused: %s", tool, args, text)
	}
	for _, say := range says {
		if !strings.Contains(text, say) {
			t.Errorf("%s %v: the refusal lacks %q: %s", tool, args, say, text)
		}
	}
	if after := state(); after != before {
		t.Fatalf("%s %v was refused, yet mail went from %s to %s", tool, args, before, after)
	}
	return text
}

func (f *mcpDeleteFixture) done(t *testing.T, tool string, args map[string]any) map[string]any {
	t.Helper()
	out, isErr, text := f.call(tool, args)
	if isErr {
		t.Fatalf("%s %v: %s", tool, args, text)
	}
	result, _ := out["result"].(map[string]any)
	return result
}

func toTrash(ids ...string) map[string]any { return map[string]any{"message_ids": ids} }

// forGood is a confirmed call; named is each message's ID and then its subject.
func forGood(named ...string) map[string]any {
	messages := []map[string]any{}
	for i := 0; i < len(named); i += 2 {
		messages = append(messages, map[string]any{"message_id": named[i], "subject": named[i+1]})
	}
	return map[string]any{"messages": messages, "confirm": true}
}

// delete_messages takes mail to Trash and no further. For a message already
// there, or in a mailbox without a Trash, it moves none of the call's
// messages, says which one it is and names the other tool.
func TestMCPDeleteMessagesMovesAllOrNothing(t *testing.T) {
	f := newMCPDeleteFixture(t)
	lunch, report := f.save(t, "Lunch on Friday?", "own-inbox"), f.save(t, "The report", "own-inbox")
	ticket := f.save(t, "Ticket", "support-inbox")
	if result := f.done(t, "delete_messages", toTrash(ticket, lunch, lunch, "0"+lunch)); result["updated"] != 2.0 {
		t.Errorf("result = %v", result)
	}
	if got := f.where(t, ticket, lunch, report); !slices.Equal(got, []string{"support-trash", "own-trash", "own-inbox"}) {
		t.Fatalf("the messages are in %v, want each mailbox's own Trash", got)
	}

	text := f.refused(t, "delete_messages", toTrash(report, lunch), "already in Trash: "+lunch, "delete_messages_for_good")
	if strings.Contains(text, report) {
		t.Errorf("the refusal names the message that could move: %s", text)
	}
	f.refused(t, "delete_messages", toTrash(ticket, report), "already in Trash: "+ticket)
	f.refused(t, "delete_messages", toTrash(report, "987654"), "987654")
	f.refused(t, "delete_messages", toTrash(report, " "), "not a message ID")
	f.refused(t, "delete_messages", toTrash(), "message_ids is required")
	f.refused(t, "delete_messages", toTrash(slices.Repeat([]string{report}, 201)...), "at most 200")

	// The shared mailbox has no Trash any more. The account's own is never
	// used in its place.
	other := f.save(t, "Another ticket", "support-inbox")
	f.exec(t, `UPDATE folders SET shared_role = 'custom' WHERE id = 'support-trash'`)
	f.refused(t, "delete_messages", toTrash(report, other), "no Trash: "+other, "delete_messages_for_good")
}

// A message in several folders: one of them moves, unless its mailbox's Trash
// has the message already. Another mailbox's Trash doesn't count.
func TestMCPDeleteMessagesInSeveralFolders(t *testing.T) {
	f := newMCPDeleteFixture(t)
	id := f.save(t, "Notes to self", "own-sent", "own-inbox")
	f.done(t, "delete_messages", toTrash(id))
	if got := f.where(t, id); got[0] != "own-sent,own-trash" {
		t.Fatalf("the message is in %q", got)
	}
	f.refused(t, "delete_messages", toTrash(id), "already in Trash: "+id)

	shared := f.save(t, "Offer", "support-trash", "own-inbox")
	f.done(t, "delete_messages", toTrash(shared))
	if got := f.where(t, shared); got[0] != "own-trash,support-trash" {
		t.Fatalf("the message is in %q", got)
	}
}

// With thread the conversation's messages in the same folder go too, also when
// two of them are named.
func TestMCPDeleteMessagesMovesConversations(t *testing.T) {
	f := newMCPDeleteFixture(t)
	first, second := f.save(t, "Lunch", "own-inbox"), f.save(t, "Re: Lunch", "own-inbox")
	sent, report := f.save(t, "Re: Lunch", "own-sent"), f.save(t, "The report", "own-inbox")
	f.exec(t, `UPDATE messages SET thread_id = 'lunch' WHERE id IN (?, ?, ?)`, first, second, sent)
	f.done(t, "delete_messages", map[string]any{"message_ids": []string{first, second}, "thread": true})
	if got := f.where(t, first, second, sent, report); !slices.Equal(got, []string{"own-trash", "own-trash", "own-sent", "own-inbox"}) {
		t.Fatalf("the messages are in %v", got)
	}
	f.refused(t, "delete_messages", map[string]any{"message_ids": []string{report, first}, "thread": true}, "already in Trash: "+first)
}

// A client that still asks delete_messages to delete for good is refused: an
// argument it no longer takes isn't ignored, or the client would believe the
// mail is gone.
func TestMCPDeleteMessagesRefusesItsOldArguments(t *testing.T) {
	f := newMCPDeleteFixture(t)
	id := f.save(t, "Lunch on Friday?", "own-inbox")
	for _, name := range []string{"permanent", "confirm"} {
		for _, value := range []bool{true, false} {
			f.refused(t, "delete_messages", map[string]any{"message_ids": []string{id}, name: value}, name)
		}
	}
}

// delete_messages_for_good deletes mail in Trash, or in a mailbox that has no
// Trash, and sends anything else to delete_messages.
func TestMCPDeleteForGoodOnlyFromTrash(t *testing.T) {
	f := newMCPDeleteFixture(t)
	trashed, kept := f.save(t, "Old offer", "own-trash"), f.save(t, "Lunch on Friday?", "own-inbox")
	ticket := f.save(t, "Ticket", "support-inbox")
	f.refused(t, "delete_messages_for_good", forGood(trashed, "Old offer", kept, "Lunch on Friday?"), "not in Trash: "+kept, "delete_messages")
	f.refused(t, "delete_messages_for_good", forGood(ticket, "Ticket"), "not in Trash: "+ticket)

	if result := f.done(t, "delete_messages_for_good", forGood(trashed, "Old offer")); result["updated"] != 1.0 || result["still_in"] != nil {
		t.Errorf("result = %v", result)
	}
	f.exec(t, `UPDATE folders SET shared_role = 'custom' WHERE id = 'support-trash'`)
	f.done(t, "delete_messages_for_good", forGood(ticket, "Ticket"))
	if got := f.where(t, trashed, kept, ticket); !slices.Equal(got, []string{"", "own-inbox", ""}) {
		t.Fatalf("the messages are in %q", got)
	}
	if f.queued(t, storage.MessageMutationDelete) != 2 || f.queued(t, storage.MessageMutationMove) != 0 {
		t.Fatal("want two deletions queued and no move")
	}
	// Deleted already, it is no message any more.
	f.refused(t, "delete_messages_for_good", forGood(trashed, "Old offer"), "no message")
}

// Local folders have no server: the message goes at once.
func TestMCPDeleteInLocalFolders(t *testing.T) {
	f := newMCPDeleteFixture(t)
	account, err := f.db.EnsureLocalFoldersAccount(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	id := f.save(t, "Old offer", storage.LocalFolderID(account, "archive"))
	f.refused(t, "delete_messages_for_good", forGood(id, "Old offer"), "not in Trash: "+id)
	f.done(t, "delete_messages", toTrash(id))
	if got := f.where(t, id); got[0] != storage.LocalFolderID(account, "trash") {
		t.Fatalf("the message is in %q", got)
	}
	f.done(t, "delete_messages_for_good", forGood(id, "Old offer"))
	if got := f.where(t, id); got[0] != "" || f.queued(t, storage.MessageMutationDelete) != 0 {
		t.Fatalf("the message is in %q", got)
	}
}

// Only the copy in Trash goes, and the answer names the folders that still
// have the message, but none of a mailbox turned off.
func TestMCPDeleteForGoodLeavesOtherCopies(t *testing.T) {
	f := newMCPDeleteFixture(t)
	id := f.save(t, "Notes to self", "own-inbox", "own-sent", "own-trash", "support-inbox")
	result := f.done(t, "delete_messages_for_good", forGood(id, "Notes to self"))
	if got := f.where(t, id); got[0] != "own-inbox,own-sent,support-inbox" {
		t.Fatalf("the message is in %q", got)
	}
	named := func(folderID, folder, mailbox string) map[string]any {
		copy := map[string]any{"message_id": id, "folder_id": folderID, "folder": folder}
		if mailbox != "" {
			copy["shared_mailbox"] = mailbox
		}
		return copy
	}
	want := []any{named("own-inbox", "Inbox", ""), named("own-sent", "Sent", ""), named("support-inbox", "INBOX", "support@example.com")}
	if fmt.Sprint(result["still_in"]) != fmt.Sprint(want) {
		t.Errorf("still_in = %v, want %v", result["still_in"], want)
	}
	f.refused(t, "delete_messages_for_good", forGood(id, "Notes to self"), "not in Trash: "+id)

	off := f.save(t, "Offer", "own-trash", "support-inbox")
	if err := f.db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	if result := f.done(t, "delete_messages_for_good", forGood(off, "Offer")); result["still_in"] != nil || f.where(t, off)[0] != "support-inbox" {
		t.Errorf("result = %v, the message is in %q", result, f.where(t, off))
	}
	for tool, args := range map[string]map[string]any{"delete_messages": toTrash(off), "delete_messages_for_good": forGood(off, "Offer")} {
		f.refused(t, tool, args, "no message")
	}
}

// Copies that Outlook and JMAP keep under IDs of their own go one by one, so
// the one outside Trash stays. Gmail has one message, whose folders are labels,
// so it goes from all.
func TestMCPDeleteForGoodByProviderCopies(t *testing.T) {
	for provider, left := range map[string]string{"outlook": "own-sent", "jmap": "own-sent", "gmail": ""} {
		t.Run(provider, func(t *testing.T) {
			f := newMCPDeleteFixture(t)
			id := f.save(t, "Notes to self", "own-sent", "own-trash")
			f.exec(t, `UPDATE accounts SET provider = ? WHERE id = 'victim-account'`, provider)
			f.exec(t, `UPDATE message_folder_state SET remote_message_id = CASE WHEN ? = 'gmail' THEN 'one' ELSE folder_id END WHERE message_id = ?`, provider, id)
			result := f.done(t, "delete_messages_for_good", forGood(id, "Notes to self"))
			if got := f.where(t, id); got[0] != left || (result["still_in"] == nil) != (left == "") {
				t.Fatalf("the message is in %q, result = %v", got, result)
			}
		})
	}
}

// Until Outlook or JMAP has named a message's copies, Gofer can't delete one
// and keep the other, so the call waits for the sync. IMAP tells them apart by
// folder.
func TestMCPDeleteForGoodWaitsForCopiesToBeNamed(t *testing.T) {
	for _, provider := range []string{"outlook", "jmap", "imap"} {
		t.Run(provider, func(t *testing.T) {
			f := newMCPDeleteFixture(t)
			id, alone := f.save(t, "Notes to self", "own-trash", "support-inbox"), f.save(t, "Old offer", "own-trash")
			f.exec(t, `UPDATE accounts SET provider = ? WHERE id = 'victim-account'`, provider)
			// The other copy counts also in a mailbox turned off.
			if err := f.db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
				t.Fatal(err)
			}
			if provider != "imap" {
				text := f.refused(t, "delete_messages_for_good", forGood(alone, "Old offer", id, "Notes to self"), "still being synced: "+id)
				if strings.Contains(text, "support") {
					t.Errorf("the refusal names a mailbox turned off: %s", text)
				}
				f.exec(t, `UPDATE message_folder_state SET remote_message_id = 'trashed' WHERE message_id = ? AND folder_id = 'own-trash'`, id)
			}
			f.done(t, "delete_messages_for_good", forGood(alone, "Old offer", id, "Notes to self"))
			if got := f.where(t, alone, id); !slices.Equal(got, []string{"", "support-inbox"}) {
				t.Fatalf("the messages are in %q", got)
			}
		})
	}
}

// web sends one of the web app's own requests, as the signed-in owner.
func (f *mcpDeleteFixture) web(path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	f.h.mcpDispatch.ServeHTTP(rec, ownerRequest(httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))))
	return rec
}

// JMAP can have one email in several folders, under one ID. Deleting it takes
// it from all of them, so the call is refused, and works once the email was
// moved in Gofer from its other folders to the one it is deleted from.
func TestMCPDeleteForGoodRefusesOneEmailInSeveralFolders(t *testing.T) {
	oneEmail := func(t *testing.T, f *mcpDeleteFixture, provider, folder, other string) string {
		t.Helper()
		id := f.save(t, "Offer", folder, other)
		f.exec(t, `UPDATE accounts SET provider = ? WHERE id = 'victim-account'`, provider)
		f.exec(t, `UPDATE message_folder_state SET remote_message_id = 'M1' WHERE message_id = ?`, id)
		return id
	}
	thenMoved := func(t *testing.T, f *mcpDeleteFixture, id, from, to string) {
		t.Helper()
		if rec := f.web("/api/messages/move", `{"targets":[{"id":"`+id+`"}],"source_folder_id":"`+from+`","folder_id":"`+to+`"}`); rec.Code != http.StatusOK || f.where(t, id)[0] != to {
			t.Fatalf("move from %s to %s: %d %s, the message is in %q", from, to, rec.Code, rec.Body, f.where(t, id))
		}
		f.done(t, "delete_messages_for_good", forGood(id, "Offer"))
		if got := f.where(t, id); got[0] != "" || f.queued(t, storage.MessageMutationDelete) != 1 {
			t.Fatalf("the message is in %q", got)
		}
	}

	t.Run("after delete_messages", func(t *testing.T) {
		f := newMCPDeleteFixture(t)
		id := oneEmail(t, f, "jmap", "own-inbox", "own-sent")
		f.done(t, "delete_messages", toTrash(id))
		if got := f.where(t, id); got[0] != "own-sent,own-trash" {
			t.Fatalf("the message is in %q", got)
		}
		text := f.refused(t, "delete_messages_for_good", forGood(id, "Offer"), "one email in several folders", id+" (Trash, Sent)")
		if strings.Contains(text, "synced") {
			t.Errorf("the refusal tells the client to wait: %s", text)
		}
		thenMoved(t, f, id, "own-sent", "own-trash")
	})
	t.Run("no Trash", func(t *testing.T) {
		f := newMCPDeleteFixture(t)
		f.exec(t, `UPDATE folders SET role = 'custom' WHERE id = 'own-trash'`)
		id := oneEmail(t, f, "jmap", "own-sent", "own-inbox")
		f.refused(t, "delete_messages_for_good", forGood(id, "Offer"), id+" (Inbox, Sent)")
		thenMoved(t, f, id, "own-sent", "own-inbox")
	})
	t.Run("in a mailbox the token can't reach", func(t *testing.T) {
		f := newMCPDeleteFixture(t, mcpOwnMailboxKey("victim-account"))
		id := oneEmail(t, f, "jmap", "own-trash", "support-inbox")
		text := f.refused(t, "delete_messages_for_good", forGood(id, "Offer"), id+" (Trash)")
		if strings.Contains(text, "support") || strings.Contains(text, "INBOX") {
			t.Errorf("the refusal names the other folder: %s", text)
		}
	})
	// An Outlook message is in one folder and its sync drops any other, so two
	// aren't expected. Should they be there, the next sync settles it.
	t.Run("outlook", func(t *testing.T) {
		f := newMCPDeleteFixture(t)
		id := oneEmail(t, f, "outlook", "own-trash", "own-sent")
		f.refused(t, "delete_messages_for_good", forGood(id, "Offer"), "still being synced: "+id)
	})
}

// When the change can't be saved, the client learns that nothing was changed.
func TestMCPDeleteThatCannotBeSaved(t *testing.T) {
	f := newMCPDeleteFixture(t)
	first, second := f.save(t, "Offer", "own-inbox"), f.save(t, "Old offer", "own-trash")
	f.exec(t, `CREATE TRIGGER reject_queue BEFORE INSERT ON message_mutations BEGIN SELECT RAISE(ABORT, 'reject'); END`)
	f.refused(t, "delete_messages", toTrash(first), "nothing was changed")
	f.refused(t, "delete_messages_for_good", forGood(second, "Old offer"), "nothing was changed")
}

// all_or_none acts on the folder the caller found each message in, and never
// picks one itself.
func TestDeleteAllOrNoneNeedsFolders(t *testing.T) {
	f := newMCPDeleteFixture(t)
	first, second := f.save(t, "Offer", "own-inbox"), f.save(t, "The report", "own-inbox")
	for _, forGood := range []string{"true", "false"} {
		rec := f.web("/api/messages/delete", `{"all_or_none":true,"for_good":`+forGood+`,"folder_id":"own-inbox","targets":[{"id":"`+first+`","folder_id":"own-inbox"},{"id":"`+second+`"}]}`)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("for_good %s: status %d %s", forGood, rec.Code, rec.Body)
		}
		if got := f.where(t, first, second); !slices.Equal(got, []string{"own-inbox", "own-inbox"}) {
			t.Fatalf("the messages are in %q", got)
		}
	}
}

func TestMCPDeleteForGoodNeedsConfirm(t *testing.T) {
	f := newMCPDeleteFixture(t)
	id := f.save(t, "Old offer", "own-trash")
	args := forGood(id, "Old offer")
	args["confirm"] = false
	f.refused(t, "delete_messages_for_good", args, "confirm: true")
	delete(args, "confirm")
	f.refused(t, "delete_messages_for_good", args, "confirm: true")
	f.done(t, "delete_messages_for_good", forGood(id, "Old offer"))
}

// Each message is named by its subject as well. One wrong subject refuses the
// whole call. The refusal doesn't give the right one: a token may organize
// mail without being allowed to read it.
func TestMCPDeleteForGoodChecksSubjects(t *testing.T) {
	f := newMCPDeleteFixture(t)
	offer, report := f.save(t, "Offer, revised", "own-trash"), f.save(t, "The report", "own-trash")
	for name, subject := range map[string]string{
		"another": "Lunch on Friday?", "a part": "Offer", "letter case": "offer, revised", "none": "", "another message's": "The report",
	} {
		t.Run(name, func(t *testing.T) {
			text := f.refused(t, "delete_messages_for_good", forGood(report, "The report", offer, subject), "subject", offer)
			if strings.Contains(text, "Offer, revised") {
				t.Errorf("the refusal gives the subject: %s", text)
			}
		})
	}
	f.refused(t, "delete_messages_for_good", forGood(offer, "Offer, revised", offer, "The report"), offer)
	f.refused(t, "delete_messages_for_good", forGood(offer, "Offer, revised", "987654", "The report"), "987654")
	f.refused(t, "delete_messages_for_good", forGood(offer, "Offer, revised", "", ""), "not a message ID")
	f.refused(t, "delete_messages_for_good", forGood(), "messages is required")
	f.refused(t, "delete_messages_for_good", forGood(slices.Repeat([]string{offer, "Offer, revised"}, 201)...), "at most 200")
	// Without a subject, or with a conversation, whose other messages the
	// call wouldn't name.
	f.refused(t, "delete_messages_for_good", map[string]any{"messages": []map[string]any{{"message_id": offer}}, "confirm": true}, "subject")
	withThread := forGood(offer, "Offer, revised")
	withThread["thread"] = true
	f.refused(t, "delete_messages_for_good", withThread, "thread")

	blank, noSubject := f.save(t, "", "own-trash"), f.save(t, "(no subject)", "own-trash")
	folded := f.save(t, " Notes\r\n for  Friday ", "own-trash")
	f.done(t, "delete_messages_for_good", forGood(blank, "(no subject)", noSubject, "", folded, "Notes for Friday\n", offer, " Offer, revised ", offer, "Offer, revised"))
	if got := f.where(t, blank, noSubject, folded, offer, report); !slices.Equal(got, []string{"", "", "", "", "own-trash"}) {
		t.Fatalf("the messages are in %q", got)
	}
}

// Only the named message of a conversation goes.
func TestMCPDeleteForGoodLeavesTheConversation(t *testing.T) {
	f := newMCPDeleteFixture(t)
	first, second := f.save(t, "Lunch", "own-trash"), f.save(t, "Re: Lunch", "own-trash")
	f.exec(t, `UPDATE messages SET thread_id = 'lunch' WHERE id IN (?, ?)`, first, second)
	f.done(t, "delete_messages_for_good", forGood(first, "Lunch"))
	if got := f.where(t, first, second); !slices.Equal(got, []string{"", "own-trash"}) {
		t.Fatalf("the messages are in %q", got)
	}
}

// A message may move while a call runs, after the tool looked where it is. One
// that reaches Trash isn't deleted by delete_messages, one that leaves it isn't
// deleted for good, and the call's other messages stay where they are.
func TestMCPDeleteWhileAMessageMoves(t *testing.T) {
	for _, test := range []struct {
		tool, from, to string
	}{
		{"delete_messages", "own-inbox", "own-trash"},
		{"delete_messages", "own-inbox", "own-sent"},
		{"delete_messages_for_good", "own-trash", "own-inbox"},
		{"delete_messages_for_good", "own-trash", "support-trash"},
	} {
		t.Run(test.tool+" to "+test.to, func(t *testing.T) {
			f := newMCPDeleteFixture(t)
			first, moving := f.save(t, "Lunch on Friday?", test.from), f.save(t, "The report", test.from)
			routes, moved := f.h.mcpDispatch, 0
			f.h.SetMCPDispatch(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/messages/delete" {
					moved++
					f.exec(t, `UPDATE message_folder_state SET folder_id = ? WHERE message_id = ?`, test.to, moving)
				}
				routes.ServeHTTP(w, r)
			}))
			args := toTrash(first, moving)
			if test.tool == "delete_messages_for_good" {
				args = forGood(first, "Lunch on Friday?", moving, "The report")
			}
			_, isErr, text := f.call(test.tool, args)
			if !isErr || moved != 1 || !strings.Contains(text, "nothing was changed") {
				t.Errorf("%v %s, moved %d times", isErr, text, moved)
			}
			if got := f.where(t, first, moving); !slices.Equal(got, []string{test.from, test.to}) {
				t.Errorf("the messages are in %q", got)
			}
			if f.queued(t, storage.MessageMutationDelete)+f.queued(t, storage.MessageMutationMove) != 0 {
				t.Error("a change was queued")
			}
		})
	}
}

// The same when the message moves after the action itself looked: the
// transaction that moves the messages looks for each in its folder.
func TestMoveAllToTrashWhileAMessageMoves(t *testing.T) {
	f := newMCPDeleteFixture(t)
	first, moving := f.save(t, "Lunch on Friday?", "own-inbox"), f.save(t, "The report", "own-inbox")
	ctx := ownerRequest(httptest.NewRequest(http.MethodPost, "/api/messages/delete", nil)).Context()
	targets, err := f.h.resolveOwnedMessageTargets(ctx, []messageBulkTarget{{ID: first}, {ID: moving}}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE message_folder_state SET folder_id = 'own-trash' WHERE message_id = ?`, moving)
	_, err = f.h.moveAllToTrash(ctx, httptest.NewRecorder(), append(targets[0].Infos, targets[1].Infos...))
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("moveAllToTrash() error = %v, want sql.ErrNoRows", err)
	}
	if got := f.where(t, first, moving); !slices.Equal(got, []string{"own-inbox", "own-trash"}) || f.queued(t, storage.MessageMutationMove) != 0 {
		t.Fatalf("the messages are in %q", got)
	}
}

// Of calls made at once for the same message one succeeds: a second move to
// Trash doesn't delete it, and it is deleted for good once.
func TestMCPDeleteCalledAtOnce(t *testing.T) {
	f := newMCPDeleteFixture(t)
	atOnce := func(tool string, args map[string]any) {
		t.Helper()
		var wg sync.WaitGroup
		var succeeded atomic.Int32
		for range 4 {
			wg.Go(func() {
				if _, isErr, _ := f.call(tool, args); !isErr {
					succeeded.Add(1)
				}
			})
		}
		wg.Wait()
		if n := succeeded.Load(); n != 1 {
			t.Fatalf("%d calls of %s succeeded, want one", n, tool)
		}
	}
	for deleted := range 5 {
		id := f.save(t, "Lunch on Friday?", "own-inbox")
		atOnce("delete_messages", toTrash(id))
		if got := f.where(t, id); got[0] != "own-trash" || f.queued(t, storage.MessageMutationDelete) != deleted {
			t.Fatalf("the message is in %q", got)
		}
		atOnce("delete_messages_for_good", forGood(id, "Lunch on Friday?"))
		if got := f.where(t, id); got[0] != "" || f.queued(t, storage.MessageMutationDelete) != deleted+1 {
			t.Fatalf("the message is in %q", got)
		}
	}
}

// Both tools say what they did to sends still waiting on the messages.
func TestMCPDeleteCountsCanceledSends(t *testing.T) {
	f := newMCPDeleteFixture(t)
	draft, trashed := f.save(t, "Later", "own-drafts"), f.save(t, "Never", "own-trash")
	for _, id := range []string{draft, trashed} {
		messageID, _ := strconv.ParseInt(id, 10, 64)
		queueWaitingSendTest(t, f.db, "victim-account", messageID)
	}
	for tool, args := range map[string]map[string]any{"delete_messages": toTrash(draft), "delete_messages_for_good": forGood(trashed, "Never")} {
		result := f.done(t, tool, args)
		if result["sends_canceled"] != 1.0 || result["sends_sending"] != 0.0 || result["sends_uncertain"] != 0.0 {
			t.Errorf("%s: result = %v", tool, result)
		}
	}
}

// A token limited to some mailboxes acts only on the copies in them, and is
// told nothing of the others: neither a subject nor a folder.
func TestMCPDeleteWithALimitedToken(t *testing.T) {
	f := newMCPDeleteFixture(t, mcpOwnMailboxKey("victim-account"))
	for _, folder := range []string{"support-inbox", "support-trash"} {
		id := f.save(t, "Ticket", folder)
		for tool, both := range map[string][2]map[string]any{
			"delete_messages":          {toTrash(id), toTrash("987654")},
			"delete_messages_for_good": {forGood(id, "Offer"), forGood("987654", "Offer")},
		} {
			text, none := f.refused(t, tool, both[0]), f.refused(t, tool, both[1])
			if text != none {
				t.Errorf("%s: a message in another mailbox: %s\nno message: %s", tool, text, none)
			}
		}
	}
	id := f.save(t, "Offer", "support-trash", "own-inbox")
	f.refused(t, "delete_messages_for_good", forGood(id, "Offer"), "not in Trash: "+id)
	f.refused(t, "delete_messages", map[string]any{"message_ids": []string{id}, "thread": true}, "leave thread out")
	f.done(t, "delete_messages", toTrash(id))
	if result := f.done(t, "delete_messages_for_good", forGood(id, "Offer")); result["still_in"] != nil || f.where(t, id)[0] != "support-trash" {
		t.Errorf("result = %v, the message is in %q", result, f.where(t, id))
	}
}
