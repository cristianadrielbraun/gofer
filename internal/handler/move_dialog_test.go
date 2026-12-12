package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The Move dialog of a message in a conversation moves the conversation when
// the toolbar opened it, and only the message when the message's own menu
// did. Moving the conversation takes its emails in the folder it's moved out
// of, and the dialog says so, and how many.
func TestMoveDialogFollowsTheButtonThatOpenedIt(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO folders (id, account_id, remote_id, name, role) VALUES
			('owner-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox'),
			('owner-sent', 'victim-account', 'Sent', 'Sent', 'sent');
		INSERT INTO messages (id, account_id, thread_id, subject, from_email, snippet, date_received) VALUES
			(201, 'victim-account', 'lunch', 'Lunch on Friday?', 'pia@example.test', 'Shall we?', '2024-05-02 09:00:00'),
			(202, 'victim-account', 'lunch', 'Re: Lunch on Friday?', 'pia@example.test', 'Noon?', '2024-05-02 10:00:00'),
			(203, 'victim-account', 'lunch', 'Re: Lunch on Friday?', 'owner@example.com', 'Sounds good', '2024-05-02 11:00:00');
		INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (201, 'owner-inbox', 1), (202, 'owner-inbox', 2), (203, 'owner-sent', 1);`); err != nil {
		t.Fatal(err)
	}
	dialog := func(query string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/email/202/move"+query, nil)
		req.SetPathValue("id", "202")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		h.handleMoveDialog(rec, ownerRequest(req))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	const threadConfirm = `[&#34;confirmMoveDialog&#34;,&#34;202&#34;,true]`
	const messageConfirm = `[&#34;confirmMoveDialog&#34;,&#34;202&#34;,false]`
	for query, want := range map[string]string{"?folder_id=owner-inbox": threadConfirm, "?folder_id=owner-inbox&thread=1": threadConfirm, "?folder_id=owner-inbox&thread=0": messageConfirm} {
		if got := dialog(query); !strings.Contains(got, want) {
			t.Fatalf("dialog%s should confirm with %s: %s", query, want, got)
		}
	}

	thread := dialog("?folder_id=owner-inbox&thread=1")
	for _, want := range []string{"The 2 emails in Inbox will move. The one in Sent stays where it is.", `data-mail-move-count="2"`} {
		if !strings.Contains(thread, want) {
			t.Fatalf("the conversation's dialog is missing %q: %s", want, thread)
		}
	}
	message := dialog("?folder_id=owner-inbox&thread=0")
	if strings.Contains(message, "data-mail-move-scope") || !strings.Contains(message, `data-mail-move-count="0"`) {
		t.Fatalf("one email's dialog shouldn't count a conversation: %s", message)
	}
}
