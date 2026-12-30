package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// A draft Gofer no longer has, deleted from another device say, leaves no
// copy behind in another mailbox, so an Outlook account sends the message as
// every other account does instead of refusing it.
func TestOutlookSendsWhenTheDraftIsGone(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	if _, err := db.Write().Exec(`UPDATE accounts SET provider = 'outlook' WHERE id = 'victim-account'`); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.handleCompose(rec, composeIdentityRequest(t, "/compose", url.Values{
		"account_id": {"victim-account"}, "draft_id": {"<gone-draft@example.com>"},
		"to": {"alex@example.com"}, "subject": {"Lunch on Friday?"}, "body": {"Are you free?"},
	}))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
	var response map[string]string
	_ = json.NewDecoder(rec.Body).Decode(&response)
	if _, err := db.GetOutgoingSend(t.Context(), response["send_id"]); err != nil {
		t.Fatalf("queued send: %v", err)
	}
}
