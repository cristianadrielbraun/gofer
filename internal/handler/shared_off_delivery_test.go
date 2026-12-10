package handler

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// A message scheduled from a shared mailbox that is turned off before it is
// due isn't sent from it: it fails, saying why, and goes out once the mailbox
// is on again and it is retried.
func TestScheduledMailFromATurnedOffSharedMailboxIsNotSent(t *testing.T) {
	ctx := context.Background()
	h, db, fake := newGmailOutgoingTestHandler(t, "user@example.com")
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "acc", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	to, _ := message.ParseAddressList("customer@example.net")
	msg := &message.OutgoingMessage{
		FromName: "Support", FromEmail: "support@example.com", To: to, Subject: "Your ticket", TextBody: "We fixed it.",
		MessageID: "<ticket@example.com>", Date: time.Now().UTC(),
	}
	queued, err := h.queueOutgoingMessage(ctx, "acc", 0, "", msg, time.Now().Add(-time.Second), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetSharedMailboxEnabled(ctx, "acc", "support@example.com", false); err != nil {
		t.Fatal(err)
	}

	h.runDueOutgoingSends(ctx)

	if fake.delivered != nil {
		t.Fatal("sent from a turned-off shared mailbox")
	}
	send, err := db.GetOutgoingSend(ctx, queued.ID)
	if err != nil || send.Status != storage.OutgoingSendFailed || send.LastError != errComposeSharedMailboxOff.Error() {
		t.Fatalf("send = %q %q, %v", send.Status, send.LastError, err)
	}

	if err := db.SetSharedMailboxEnabled(ctx, "acc", "support@example.com", true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RetryOutgoingSend(ctx, "default", queued.ID, false); err != nil {
		t.Fatal(err)
	}
	h.runDueOutgoingSends(ctx)
	if send, err := db.GetOutgoingSend(ctx, queued.ID); err != nil || send.Status != storage.OutgoingSendSent || fake.delivered == nil {
		t.Fatalf("retried send = %q, %v", send.Status, err)
	}
}

// Mail queued in a user's own storage is checked the same way.
func TestUserScheduledMailFromATurnedOffSharedMailboxIsNotSent(t *testing.T) {
	f := newUserContactPushFixture(t, "imap", nil)
	s := &userMailDeliveryScope{runner: &userMailDelivery{h: f.h}, owner: "alice", id: f.accounts["alice"].ID}
	var queued storage.OutgoingSend
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(local *config.AccountStore, db *storage.DB) error {
		var err error
		if s.cfg, err = local.GetConfig(t.Context(), s.id); err != nil {
			return err
		}
		if _, _, err := db.ApplySharedMailboxDiscovery(t.Context(), s.id, []string{"support@example.com"}, true, time.Now()); err != nil {
			return err
		}
		snapshot, _ := json.Marshal(outgoingMessageSnapshot{MessageID: "<ticket@example.com>"})
		if queued, err = db.QueueOutgoingSend(t.Context(), storage.QueueOutgoingSendInput{
			AccountID: s.id, Transport: storage.OutgoingTransportSMTP, EnvelopeFrom: "support@example.com",
			EnvelopeRecipients: []string{"customer@example.net"}, MIMEData: []byte("Subject: Your ticket\r\n\r\nWe fixed it.\r\n"),
			MessageJSON: snapshot, SendAfter: time.Now().Add(-time.Second), IsScheduled: true,
		}); err != nil {
			return err
		}
		return db.SetSharedMailboxEnabled(t.Context(), s.id, "support@example.com", false)
	}); err != nil {
		t.Fatal(err)
	}

	if more, err := s.send(t.Context()); !more || err != nil {
		t.Fatalf("send() = %v, %v", more, err)
	}

	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		send, err := db.GetOutgoingSend(t.Context(), queued.ID)
		if err != nil || send.Status != storage.OutgoingSendFailed || send.LastError != errComposeSharedMailboxOff.Error() {
			t.Fatalf("send = %q %q, %v", send.Status, send.LastError, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// With per-user storage too, a message sent over JMAP is kept locally in the
// Sent of the account it went out through.
func TestUserJMAPSentCopyGoesWhereTheServerKeptIt(t *testing.T) {
	for _, tt := range []struct {
		name             string
		identities       map[string][]string
		sharedSubmission bool
		through, want    string
	}{
		{"through the shared mailbox", map[string][]string{"a1": {"alice@example.com"}, "a2": {"support@example.com"}}, true, "a2", "support-sent"},
		{"as the shared mailbox through the login's", map[string][]string{"a1": {"alice@example.com", "support@example.com"}}, false, "a1", "own-sent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := newSendingJMAPServer(t, tt.identities, tt.sharedSubmission)
			f := newUserContactPushFixture(t, "jmap", server.Config.Handler)
			f.h.blobStore = store.NewBlobStore(t.TempDir())
			s := &userMailDeliveryScope{runner: &userMailDelivery{h: f.h}, owner: "alice", id: f.accounts["alice"].ID, password: "synthetic"}
			var queued storage.OutgoingSend
			if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(local *config.AccountStore, db *storage.DB) error {
				var err error
				if s.cfg, err = local.GetConfig(t.Context(), s.id); err != nil {
					return err
				}
				if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
					{ID: "own-sent", AccountID: s.id, RemoteID: "Sent", ProviderRemoteID: "sent", Name: "Sent", Role: "sent", Selectable: true},
					{ID: "support-sent", AccountID: s.id, RemoteID: "support@example.com/Sent", ProviderRemoteID: "a2:sent", Name: "Sent", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "sent"},
				}); err != nil {
					return err
				}
				if _, _, err := db.ApplySharedMailboxDiscovery(t.Context(), s.id, []string{"support@example.com"}, true, time.Now()); err != nil {
					return err
				}
				snapshot, _ := json.Marshal(outgoingMessageSnapshot{FromName: "Support", FromEmail: "support@example.com", To: []outgoingAddressSnapshot{{Address: "customer@example.net"}}, Subject: "Your ticket", TextBody: "We fixed it.", MessageID: "<ticket-reply@example.com>", Date: time.Now().UTC()})
				queued, err = db.QueueOutgoingSend(t.Context(), storage.QueueOutgoingSendInput{
					AccountID: s.id, Transport: storage.OutgoingTransportJMAP, EnvelopeFrom: "support@example.com",
					EnvelopeRecipients: []string{"customer@example.net"}, MIMEData: []byte("Subject: Your ticket\r\nMessage-ID: <ticket-reply@example.com>\r\n\r\nWe fixed it.\r\n"),
					MessageJSON: snapshot, SendAfter: time.Now().Add(-time.Second),
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}

			if more, err := s.send(t.Context()); !more || err != nil {
				t.Fatalf("send() = %v, %v", more, err)
			}
			if more, err := s.sentCopy(t.Context()); !more || err != nil {
				t.Fatalf("sentCopy() = %v, %v", more, err)
			}

			if len(server.sentThrough) != 1 || server.sentThrough[0] != tt.through {
				t.Fatalf("sent through %v, want %s", server.sentThrough, tt.through)
			}
			if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
				var folder string
				if err := db.Read().QueryRow(`SELECT mfs.folder_id FROM message_folder_state mfs JOIN messages m ON m.id = mfs.message_id WHERE m.internet_message_id = ? AND mfs.is_deleted = 0`, "<ticket-reply@example.com>").Scan(&folder); err != nil {
					return err
				}
				if folder != tt.want {
					t.Errorf("local copy in %s, want %s (send %s)", folder, tt.want, queued.ID)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
