package handler

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// senderRefusingSMTPServer is an SMTP server that turns down every sender
// for good, as a server does for an address the login may not send as.
func senderRefusingSMTPServer(t *testing.T) (string, int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
				r := textproto.NewReader(bufio.NewReader(conn))
				write := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
				write("220 fixture ready")
				for {
					line, err := r.ReadLine()
					if err != nil {
						return
					}
					switch {
					case strings.HasPrefix(line, "EHLO "):
						write("250-fixture\r\n250 AUTH PLAIN")
					case strings.HasPrefix(line, "AUTH PLAIN"):
						write("235 authenticated")
					case strings.HasPrefix(line, "MAIL FROM:"):
						write("553 5.7.1 Not allowed to send as this address")
					case line == "RSET":
						write("250 reset")
					case line == "QUIT":
						write("221 bye")
						return
					default:
						write("500 unexpected")
					}
				}
			}()
		}
	}()
	return "127.0.0.1", listener.Addr().(*net.TCPAddr).Port
}

// sharedSenderCheckOf reads what was recorded about sending as address.
func sharedSenderCheckOf(t *testing.T, db *storage.DB, accountID, address string) (string, string) {
	t.Helper()
	var check, message string
	if err := db.Read().QueryRow(`SELECT sender_check, sender_check_message FROM shared_mailbox_identities WHERE account_id = ? AND mailbox_email = ?`, accountID, address).Scan(&check, &message); err != nil {
		t.Fatal(err)
	}
	return check, message
}

// A send the server refuses for its sender records the server's reply on
// the shared mailbox's identity, as the sender check does, not Gofer's
// error text around it.
func TestRefusedSharedSenderRecordsTheServersReply(t *testing.T) {
	h, db := sharedMailboxWithoutSentOrDrafts(t)
	if err := db.MergeUISettings(t.Context(), "owner", map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(t.Context(), "victim-account", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	host, port := senderRefusingSMTPServer(t)
	if err := db.AddPlaintextTransportException(t.Context(), "smtp", host, port, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPrivateTargetException(t.Context(), "smtp", host, port, "fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE accounts SET smtp_host=?, smtp_port=?, smtp_tls_mode='plaintext' WHERE id='victim-account'`, host, port); err != nil {
		t.Fatal(err)
	}
	to, _ := message.ParseAddressList("customer@example.net")
	msg := &message.OutgoingMessage{
		FromName: "Support", FromEmail: "support@example.com", To: to,
		Subject: "Your ticket", TextBody: "We fixed it.", MessageID: "<ticket-reply@example.com>", Date: time.Now().UTC(),
	}
	if _, err := h.queueOutgoingMessage(t.Context(), "victim-account", 0, "", msg, time.Now().Add(-time.Second), false); err != nil {
		t.Fatal(err)
	}

	h.runDueOutgoingSends(t.Context())

	if check, message := sharedSenderCheckOf(t, db, "victim-account", "support@example.com"); check != storage.SenderCheckRejected || message != "553 Not allowed to send as this address" {
		t.Fatalf("sender check = %q %q", check, message)
	}
}

// With per-user storage too, the refusal records the server's reply.
func TestUserRefusedSharedSenderRecordsTheServersReply(t *testing.T) {
	host, port := senderRefusingSMTPServer(t)
	f := newUserContactPushFixture(t, "carddav", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("provider call") }))
	if err := f.system.AddPlaintextTransportException(t.Context(), "smtp", host, port, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := f.system.AddPrivateTargetException(t.Context(), "smtp", host, port, "fixture"); err != nil {
		t.Fatal(err)
	}
	s := &userMailDeliveryScope{runner: &userMailDelivery{h: f.h}, owner: "alice", id: f.accounts["alice"].ID}
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(local *config.AccountStore, db *storage.DB) error {
		if _, err := db.Write().Exec(`UPDATE accounts SET smtp_host=?, smtp_port=?, smtp_tls_mode='plaintext' WHERE id=?`, host, port, s.id); err != nil {
			return err
		}
		var err error
		if s.cfg, err = local.GetConfig(t.Context(), s.id); err != nil {
			return err
		}
		if err := db.MergeUISettings(t.Context(), "alice", map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
			return err
		}
		if _, _, err := db.ApplySharedMailboxDiscovery(t.Context(), s.id, []string{"support@example.com"}, true, time.Now()); err != nil {
			return err
		}
		snapshot, _ := json.Marshal(outgoingMessageSnapshot{FromName: "Support", FromEmail: "support@example.com", To: []outgoingAddressSnapshot{{Address: "customer@example.net"}}, Subject: "Your ticket", TextBody: "We fixed it.", MessageID: "<ticket-reply@example.com>", Date: time.Now().UTC()})
		_, err = db.QueueOutgoingSend(t.Context(), storage.QueueOutgoingSendInput{
			AccountID: s.id, Transport: storage.OutgoingTransportSMTP, EnvelopeFrom: "support@example.com",
			EnvelopeRecipients: []string{"customer@example.net"}, MIMEData: []byte("Subject: Your ticket\r\nMessage-ID: <ticket-reply@example.com>\r\n\r\nWe fixed it.\r\n"),
			MessageJSON: snapshot, SendAfter: time.Now().Add(-time.Second),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if more, _ := s.send(t.Context()); !more {
		t.Fatal("nothing was sent")
	}

	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		if check, message := sharedSenderCheckOf(t, db, s.id, "support@example.com"); check != storage.SenderCheckRejected || message != "553 Not allowed to send as this address" {
			t.Errorf("sender check = %q %q", check, message)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
