package handler

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/mail"
	"slices"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

func TestQueuedMessageBccByTransport(t *testing.T) {
	for _, provider := range []string{"imap", "jmap"} {
		t.Run(provider, func(t *testing.T) {
			h, db := newAccountOwnershipTestHandler(t)
			if _, err := db.Write().ExecContext(t.Context(), `UPDATE accounts SET provider=?, jmap_session_url='https://mail.example.test/.well-known/jmap' WHERE id='victim-account'`, provider); err != nil {
				t.Fatal(err)
			}
			msg := &message.OutgoingMessage{
				FromEmail: "owner@example.com", Subject: "Bcc in Sent", TextBody: "Private copy",
				To:  []*mail.Address{{Address: "to@example.com"}},
				CC:  []*mail.Address{{Address: "cc@example.com"}},
				Bcc: []*mail.Address{{Name: "Hidden recipient", Address: "hidden@example.com"}, {Address: "other-hidden@example.com"}},
			}
			queued, err := h.queueOutgoingMessage(t.Context(), "victim-account", 0, "", msg, time.Now(), false)
			if err != nil {
				t.Fatal(err)
			}
			// Read the persisted MIME, as delivery after a restart would.
			queued, err = db.GetOutgoingSend(t.Context(), queued.ID)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := mail.ReadMessage(bytes.NewReader(queued.MIMEData))
			if err != nil {
				t.Fatal(err)
			}
			if provider == "jmap" {
				bcc, err := stored.Header.AddressList("Bcc")
				if err != nil || len(bcc) != 2 || bcc[0].Address != "hidden@example.com" || bcc[0].Name != "Hidden recipient" || bcc[1].Address != "other-hidden@example.com" {
					t.Fatalf("queued JMAP Bcc = %q, %v", stored.Header.Get("Bcc"), err)
				}
			} else if stored.Header.Get("Bcc") != "" {
				t.Fatalf("SMTP MIME exposes Bcc: %q", stored.Header.Get("Bcc"))
			}
			if !slices.Equal(queued.EnvelopeRecipients, []string{"to@example.com", "cc@example.com", "hidden@example.com", "other-hidden@example.com"}) {
				t.Fatalf("envelope recipients = %v", queued.EnvelopeRecipients)
			}
		})
	}
}

// Mail sent to oneself is two emails on the server: the received one, which
// may have synced before the send is done, and the one kept in Sent. Tying the
// Sent copy to its email leaves the received copy tied to its own, so deleting
// one of them doesn't delete the other.
func TestJMAPSentCopyIDLeavesTheReceivedCopyAlone(t *testing.T) {
	const self = "<note-to-self@example.com>"
	sentAt := time.Now().UTC().Truncate(time.Second)
	identities := map[string][]string{"a1": {"owner@example.com", "alice@example.com"}}
	outgoing := func(from string) *message.OutgoingMessage {
		return &message.OutgoingMessage{FromEmail: from, To: []*mail.Address{{Address: from}}, Subject: "Packing list", TextBody: "Tent, stove, map.", MessageID: self, Date: sentAt}
	}
	receive := func(t *testing.T, db *storage.DB, accountID, inbox string) {
		t.Helper()
		if _, err := db.UpsertProviderSyncMessages(t.Context(), []storage.ProviderSyncMessage{{
			AccountID: accountID, FolderID: inbox, ProviderMessageID: "e-received", InternetMessageID: self, Subject: "Packing list", FromEmail: "owner@example.com", DateSent: sentAt, DateReceived: sentAt,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(t *testing.T, db *storage.DB, inbox, sent string) {
		t.Helper()
		rows, err := db.Read().Query(`SELECT s.folder_id, COALESCE(s.remote_message_id, '') FROM message_folder_state s JOIN messages m ON m.id = s.message_id WHERE m.internet_message_id = ? AND s.is_deleted = 0`, self)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]string{}
		for rows.Next() {
			var folder, id string
			if err := rows.Scan(&folder, &id); err != nil {
				t.Fatal(err)
			}
			got[folder] = id
		}
		if want := map[string]string{inbox: "e-received", sent: "e-sent"}; !maps.Equal(got, want) {
			t.Fatalf("copies = %v, want %v", got, want)
		}
	}
	// owned is a server-wide database with owner@example.com's JMAP account.
	owned := func(t *testing.T) (*Handler, *storage.DB) {
		t.Helper()
		h, db := sharedMailboxWithoutSentOrDrafts(t)
		server := newSendingJMAPServer(t, identities, false)
		endpoint, err := jmap.ParseEndpoint(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.AddPlaintextTransportException(t.Context(), "http", endpoint.Host, endpoint.Port, "fixture"); err != nil {
			t.Fatal(err)
		}
		if err := db.AddPrivateTargetException(t.Context(), "http", endpoint.Host, endpoint.Port, "fixture"); err != nil {
			t.Fatal(err)
		}
		setTestAccountType(t, h, "owner", "victim-account", "jmap")
		if err := h.accountStore.UpdateAccount(t.Context(), "victim-account", &models.CreateAccountRequest{
			Provider: "jmap", JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "owner@example.com", Password: "secret",
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
			{ID: "victim-inbox", AccountID: "victim-account", RemoteID: "Inbox", ProviderRemoteID: "inbox", Name: "Inbox", Role: "inbox", Selectable: true},
		}); err != nil {
			t.Fatal(err)
		}
		receive(t, db, "victim-account", "victim-inbox")
		return h, db
	}

	t.Run("sent by the account's server", func(t *testing.T) {
		h, db := owned(t)
		queued, err := h.queueOutgoingMessage(t.Context(), "victim-account", 0, "", outgoing("owner@example.com"), time.Now().Add(-time.Second), false)
		if err != nil {
			t.Fatal(err)
		}
		h.runDueOutgoingSends(t.Context())
		if send, err := db.GetOutgoingSend(t.Context(), queued.ID); err != nil || send.Status != storage.OutgoingSendSent {
			t.Fatalf("send = %q %q, %v", send.Status, send.LastError, err)
		}
		check(t, db, "victim-inbox", "victim-sent")
	})

	// A message an identity's own server sent is filed in Sent afterwards.
	filed := func(t *testing.T, from string) (storage.OutgoingSend, *message.OutgoingMessage) {
		t.Helper()
		msg := outgoing(from)
		raw, err := message.BuildMIMEMessage(msg)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := json.Marshal(outgoingMessageSnapshot{FromEmail: from, To: snapshotOutgoingAddresses(msg.To), Subject: msg.Subject, TextBody: msg.TextBody, MessageID: self, Date: sentAt, IdentitySMTP: true})
		if err != nil {
			t.Fatal(err)
		}
		return storage.OutgoingSend{ID: "send-self", EnvelopeFrom: from, MIMEData: raw, MessageJSON: snapshot}, msg
	}
	t.Run("filed after an identity's server sent it", func(t *testing.T) {
		h, db := owned(t)
		send, msg := filed(t, "owner@example.com")
		send.AccountID = "victim-account"
		cfg, err := h.accountStore.GetConfig(t.Context(), "victim-account")
		if err != nil {
			t.Fatal(err)
		}
		h.saveSentMessageSnapshotIn(t.Context(), "victim-account", "victim-sent", msg, send.MIMEData)
		h.fileProviderSentCopy(t.Context(), send, cfg, "victim-sent")
		check(t, db, "victim-inbox", "victim-sent")
	})
	t.Run("filed with per-user storage", func(t *testing.T) {
		f := newUserContactPushFixture(t, "jmap", newSendingJMAPServer(t, identities, false).Config.Handler)
		f.h.blobStore = store.NewBlobStore(t.TempDir())
		s := &userMailDeliveryScope{runner: &userMailDelivery{h: f.h}, owner: "alice", id: f.accounts["alice"].ID, password: "synthetic"}
		send, _ := filed(t, "alice@example.com")
		if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(local *config.AccountStore, db *storage.DB) error {
			var err error
			if s.cfg, err = local.GetConfig(t.Context(), s.id); err != nil {
				return err
			}
			if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
				{ID: "alice-inbox", AccountID: s.id, RemoteID: "Inbox", ProviderRemoteID: "inbox", Name: "Inbox", Role: "inbox", Selectable: true},
				{ID: "alice-sent", AccountID: s.id, RemoteID: "Sent", ProviderRemoteID: "sent", Name: "Sent", Role: "sent", Selectable: true},
			}); err != nil {
				return err
			}
			receive(t, db, s.id, "alice-inbox")
			queued, err := db.QueueOutgoingSend(t.Context(), storage.QueueOutgoingSendInput{
				AccountID: s.id, Transport: storage.OutgoingTransportSMTP, EnvelopeFrom: send.EnvelopeFrom,
				EnvelopeRecipients: []string{"alice@example.com"}, MIMEData: send.MIMEData, MessageJSON: send.MessageJSON, SendAfter: time.Now().Add(-time.Second),
			})
			if err != nil {
				return err
			}
			_, err = db.Write().ExecContext(t.Context(), `UPDATE outgoing_sends SET status = ?, sent_copy_status = ?, sent_copy_next_attempt_at = CURRENT_TIMESTAMP WHERE id = ?`, storage.OutgoingSendSent, storage.SentCopyPending, queued.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if more, err := s.sentCopy(t.Context()); !more || err != nil {
			t.Fatalf("sentCopy() = %v, %v", more, err)
		}
		if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
			check(t, db, "alice-inbox", "alice-sent")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
