package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Turning off conversations lists every message on its own row, and the
// filters for conversations no longer apply.
func TestEmailListSettingsFollowConversationGrouping(t *testing.T) {
	req := httptest.NewRequest("GET", "/folder/inbox?threads_only=1", nil)
	grouped := applyEmailListSettings(parseEmailFilters(req), req, map[string]string{})
	if grouped.ByMessage || !grouped.ThreadsOnly {
		t.Fatalf("by default: ByMessage %v, ThreadsOnly %v; want conversations filtered to threads", grouped.ByMessage, grouped.ThreadsOnly)
	}
	single := applyEmailListSettings(parseEmailFilters(req), req, map[string]string{"group_conversations": "false"})
	if !single.ByMessage || single.ThreadsOnly || single.NoThreads {
		t.Fatalf("without conversations: ByMessage %v, ThreadsOnly %v, NoThreads %v; want messages, unfiltered", single.ByMessage, single.ThreadsOnly, single.NoThreads)
	}
}

// The reading pane shows the whole conversation of an opened message only
// while mail is grouped into conversations.
func TestEmailPartialFollowsConversationGrouping(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('owner-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox');
		INSERT INTO messages (id, account_id, thread_id, subject, from_email, snippet, date_received) VALUES
			(201, 'victim-account', 'lunch', 'Lunch on Friday?', 'pia@example.test', 'Shall we?', '2024-05-02 09:00:00'),
			(202, 'victim-account', 'lunch', 'Re: Lunch on Friday?', 'owner@example.com', 'Sounds good', '2024-05-02 10:00:00');
		INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (201, 'owner-inbox', 1), (202, 'owner-inbox', 2);`); err != nil {
		t.Fatal(err)
	}
	cards := func() int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/email/202", nil)
		req.SetPathValue("id", "202")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		h.handleEmailPartial(rec, ownerRequest(req))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
		}
		return strings.Count(rec.Body.String(), "data-thread-card=")
	}
	if got := cards(); got != 2 {
		t.Fatalf("grouped: %d messages shown, want the conversation's 2", got)
	}
	if err := db.MergeUISettings(ctx, "owner", map[string]string{"group_conversations": "false"}); err != nil {
		t.Fatal(err)
	}
	if got := cards(); got > 1 {
		t.Fatalf("not grouped: %d messages shown, want only the one opened", got)
	}
}

// A conversation partly in Local folders opens whole, and expands whole in
// the list. The other part's messages say where they are, and stay out of
// what the toolbar shows and does for the conversation.
func TestSplitConversationOpensAndExpandsWhole(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	for _, insert := range []string{
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username) VALUES ('owner-local', 'owner', 'local', '', 'Local folders', '')`,
		`INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('owner-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox'), ('local-inbox', 'owner-local', 'Inbox', 'Inbox', 'inbox')`,
		`INSERT INTO messages (id, account_id, thread_id, internet_message_id, message_id_normalized, subject, normalized_subject, from_email, snippet, date_received) VALUES
			(301, 'owner-local', 'lunch-old', '<l1@example.test>', 'l1@example.test', 'Lunch on Friday?', 'lunch on friday?', 'pia@example.test', 'Shall we?', '2024-05-02 09:00:00'),
			(302, 'victim-account', 'lunch-new', '<l2@example.test>', 'l2@example.test', 'Re: Lunch on Friday?', 'lunch on friday?', 'pia@example.test', 'Any news?', '2024-06-02 10:00:00'),
			(303, 'victim-account', 'lunch-new', '<l3@example.test>', 'l3@example.test', 'Re: Lunch on Friday?', 'lunch on friday?', 'pia@example.test', 'Hello?', '2024-06-03 10:00:00')`,
		`INSERT INTO message_references (message_id, referenced_message_id, ordinal) VALUES (302, 'l1@example.test', 0), (303, 'l2@example.test', 0)`,
		`INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read, is_starred) VALUES (301, 'local-inbox', NULL, 0, 1), (302, 'owner-inbox', 1, 1, 0), (303, 'owner-inbox', 2, 1, 0)`,
	} {
		if _, err := db.Write().ExecContext(ctx, insert); err != nil {
			t.Fatal(err)
		}
	}
	get := func(handle http.HandlerFunc, path, name, value string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetPathValue(name, value)
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		handle(rec, ownerRequest(req))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %q", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	pane := get(h.handleEmailPartial, "/email/303", "id", "303")
	if strings.Count(pane, "data-thread-card=") != 3 || strings.Count(pane, `data-thread-other-part="owner-local"`) != 1 || !strings.Contains(pane, "Local folders · Inbox") {
		t.Errorf("reading pane: %d messages, %d of the other part, place named: %v", strings.Count(pane, "data-thread-card="), strings.Count(pane, "data-thread-other-part="), strings.Contains(pane, "Local folders · Inbox"))
	}
	// Its own two are read; the other one, unread and starred, doesn't count.
	before, after, _ := strings.Cut(pane, `data-read-thread="303"`)
	button := before[strings.LastIndex(before, "<"):] + after[:strings.Index(after, ">")]
	if !strings.Contains(button, `data-is-read="true"`) {
		t.Errorf("the toolbar's read button: %s", button)
	}
	list := get(h.handleThreadSubItems, "/threads/lunch-new?folder=inbox", "threadId", "lunch-new")
	if strings.Count(list, "data-sub-email-id=") != 3 || strings.Count(list, `data-thread-other-part="owner-local"`) != 1 || !strings.Contains(list, "Local folders · Inbox") {
		t.Errorf("expanded list:\n%s", list)
	}
}
