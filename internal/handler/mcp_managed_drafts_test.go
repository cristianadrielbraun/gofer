package handler

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A draft of Alex's waiting to be sent is not saved over through MCP: the
// save would rewrite who its waiting send goes to.
func TestManagedMCPSaveDraftRefusesAQueuedDraft(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org")
	var sendID string
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		localID, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), mailbox.accountID, mailbox.draftID)
		if err != nil {
			return err
		}
		send, err := db.QueueOutgoingSend(t.Context(), storage.QueueOutgoingSendInput{AccountID: mailbox.accountID, MessageID: localID, DraftID: mailbox.draftID,
			Transport: storage.OutgoingTransportSMTP, EnvelopeFrom: "me@example.org", EnvelopeRecipients: []string{"blake@example.com"},
			MIMEData: []byte("Subject: Notes for Friday\r\n\r\nSee you."), MessageJSON: []byte("{}"), SendAfter: time.Now().Add(2 * time.Hour), IsScheduled: true})
		sendID = send.ID
		return err
	})
	_, result := mcpCall[mcpSendOut](t, alex, "save_draft", map[string]any{"draft_id": mailbox.draftID, "to": []string{"eve@example.org"}, "subject": "Notes for Friday", "body": "See you."})
	if text := mcpResultText(result); !result.IsError || !strings.Contains(text, "waiting to be sent") || !strings.Contains(text, sendID) {
		t.Fatalf("save over a queued draft: %v %s", result.IsError, text)
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		send, err := db.GetOutgoingSend(t.Context(), sendID)
		if err == nil && (send.Status != storage.OutgoingSendPending || len(send.EnvelopeRecipients) != 1 || send.EnvelopeRecipients[0] != "blake@example.com") {
			t.Errorf("the waiting send is now %s to %v", send.Status, send.EnvelopeRecipients)
		}
		return err
	})
}

// mcpQueueBeforeDraftSave makes the next save_draft request find a send
// queued for its draft just before the save, as a send made at that moment in
// another window would: after the tool looked, before the save.
func mcpQueueBeforeDraftSave(h *Handler, queue func()) {
	routes := h.mcpDispatch
	var once sync.Once
	h.SetMCPDispatch(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/compose/draft" {
			once.Do(queue)
		}
		routes.ServeHTTP(w, r)
	}))
}

// queueDraft queues a send of Alex's draft to Blake, two hours from now,
// and returns its ID. It may run in its own goroutine, so a failure is
// reported, not fatal.
func (f *managedMCPFixture) queueDraft(t *testing.T, accountID, draftID string) string {
	ctx := t.Context()
	var sendID string
	err := f.h.ownedMailbox.withUserDB(ctx, managedMCPAlex, func(db *storage.DB) error {
		localID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, accountID, draftID)
		if err != nil {
			return err
		}
		send, err := db.QueueOutgoingSend(ctx, storage.QueueOutgoingSendInput{AccountID: accountID, MessageID: localID, DraftID: draftID,
			Transport: storage.OutgoingTransportSMTP, EnvelopeFrom: "me@example.org", EnvelopeRecipients: []string{"blake@example.com"},
			MIMEData: []byte("Subject: Notes for Friday\r\n\r\nSee you."), MessageJSON: []byte("{}"), SendAfter: time.Now().Add(2 * time.Hour), IsScheduled: true})
		sendID = send.ID
		return err
	})
	if err != nil {
		t.Error(err)
	}
	return sendID
}

// checkQueuedToBlake fails the test unless send is still waiting, to Blake.
func (f *managedMCPFixture) checkQueuedToBlake(t *testing.T, sendID string) {
	t.Helper()
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		send, err := db.GetOutgoingSend(t.Context(), sendID)
		if err == nil && (send.Status != storage.OutgoingSendPending || !slices.Equal(send.EnvelopeRecipients, []string{"blake@example.com"})) {
			t.Errorf("the waiting send is now %s to %v", send.Status, send.EnvelopeRecipients)
		}
		return err
	})
}

// A send queued after save_draft looked, but before it saved, still stops
// the save: the check is made where the save is.
func TestManagedMCPSaveDraftRefusesADraftQueuedWhileSaving(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org")
	var sendID string
	mcpQueueBeforeDraftSave(f.h, func() { sendID = f.queueDraft(t, mailbox.accountID, mailbox.draftID) })
	_, result := mcpCall[mcpSendOut](t, alex, "save_draft", map[string]any{"draft_id": mailbox.draftID, "to": []string{"eve@example.org"}, "subject": "Notes for Friday", "body": "See you."})
	if text := mcpResultText(result); sendID == "" || !result.IsError || !strings.Contains(text, "waiting to be sent") || !strings.Contains(text, sendID) {
		t.Fatalf("save over a draft queued while saving: %v %s", result.IsError, text)
	}
	f.checkQueuedToBlake(t, sendID)
}

// save_draft and a send of the same draft made at once: whichever comes
// first, the send goes to whom it was made for. This is a smoke test for
// -race: its window is small, so it passes without the check in the save's
// transaction too. TestManagedMCPSaveDraftRefusesADraftQueuedWhileSaving
// and its personal twin force the order and are the proof.
func TestManagedMCPSaveDraftRacesAQueuedSend(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org")
	for i := range 10 {
		draftID := "<race-" + strconv.Itoa(i) + "@example.com>"
		f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
			_, err := db.SaveDraftMessage(t.Context(), storage.DraftMessageInput{AccountID: mailbox.accountID, FolderID: "alex-drafts", InternetMessageID: draftID,
				FromEmail: "me@example.org", Subject: "Notes for Friday", ToRecipients: []storage.Recipient{{Email: "blake@example.com"}}})
			return err
		})
		var sendID string
		var wg sync.WaitGroup
		wg.Go(func() { sendID = f.queueDraft(t, mailbox.accountID, draftID) })
		wg.Go(func() {
			result, err := alex.CallTool(t.Context(), &mcp.CallToolParams{Name: "save_draft", Arguments: map[string]any{"draft_id": draftID, "to": []string{"eve@example.org"}, "subject": "Notes for Friday", "body": "See you."}})
			if err != nil {
				t.Error(err)
			} else if text := mcpResultText(result); result.IsError && !strings.Contains(text, "waiting to be sent") {
				t.Errorf("save_draft: %s", text)
			}
		})
		wg.Wait()
		f.checkQueuedToBlake(t, sendID)
	}
}
