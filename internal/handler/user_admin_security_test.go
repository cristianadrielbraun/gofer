package handler

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func TestOwnedAdminSecurityListsLocalTransportReferences(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`UPDATE users SET status='active' WHERE id='bob'; INSERT INTO accounts(id,user_id,email_address,imap_host,imap_port,imap_tls_mode) VALUES('central-only','alice','central-transport-secret@example.com','mail.lab.test',143,'plaintext')`); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"alice", "bob"} {
		if err := f.h.withUserDB(t.Context(), owner, func(db *storage.DB) error {
			_, err := db.Write().Exec(`UPDATE accounts SET imap_host=' Mail.Lab.Test ',imap_port=143,imap_tls_mode=' PlainText ',smtp_host='smtp.lab.test',smtp_port=25,smtp_tls_mode='plaintext'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.system.Write().Exec(`UPDATE users SET status='disabled' WHERE id='bob'`); err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []string{"imap", "smtp"} {
		host, port := "mail.lab.test", 143
		if protocol == "smtp" {
			host, port = "smtp.lab.test", 25
		}
		if err := f.system.AddPlaintextTransportException(t.Context(), protocol, host, port, "administrator"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.system.AddHTTPDiscoveryException(t.Context(), "lab.test", "administrator"); err != nil {
		t.Fatal(err)
	}
	ctx := auth.ContextWithUser(t.Context(), &auth.User{ID: "administrator", AuthVersion: 1})
	items, err := f.admin.mailSecurityExceptions(ctx)
	if err != nil || len(items) != 3 {
		t.Fatal(items, err)
	}
	for _, item := range items {
		if item.Kind == models.MailSecurityExceptionPlaintextTransport {
			if len(item.Accounts) != 2 || item.Accounts[0].ID != f.accounts["alice"].ID || item.Accounts[1].ID != f.accounts["bob"].ID {
				t.Fatal("affected local accounts", item)
			}
		} else if len(item.Accounts) != 0 {
			t.Fatal("nontransport policy gained accounts", item)
		}
		for _, account := range item.Accounts {
			if account.ID == "central-only" || strings.Contains(account.Email, "central-transport-secret") {
				t.Fatal("central mailbox listed", item)
			}
		}
	}
	if _, err := f.admin.mailSecurityExceptions(auth.ContextWithUser(t.Context(), &auth.User{ID: "alice", AuthVersion: 1})); !errors.Is(err, storage.ErrUserDiagnosticsAccess) {
		t.Fatal("private identity inspected transports", err)
	}
	if _, err := f.system.Write().Exec(`UPDATE users SET status='active' WHERE id='bob'`); err != nil {
		t.Fatal(err)
	}
	if err := f.h.withUserDB(t.Context(), "bob", func(db *storage.DB) error { _, err := db.Write().Exec(`UPDATE accounts SET is_deleting=1`); return err }); err != nil {
		t.Fatal(err)
	}
	items, err = f.admin.mailSecurityExceptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Kind == models.MailSecurityExceptionPlaintextTransport && (len(item.Accounts) != 1 || item.Accounts[0].ID != f.accounts["alice"].ID) {
			t.Fatal("deleting account included", item)
		}
	}
}

// ownedServerExceptionChange sends a server exception list's dialog on the
// Default policy a change, confirming what it changes for people.
func ownedServerExceptionChange(t *testing.T, f *ownedAdminDiagnosticFixture, setting *policy.Setting, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	path := views.AdminPolicySettingPath(setting.Key)
	dialog := f.request(path)
	if dialog.Code != 200 {
		t.Fatal(path, dialog.Code, dialog.Body.String())
	}
	form.Set("confirm_policy_impact", "1")
	return ownedSecurityPost(t, f, dialog.Body.String(), path, form)
}

func ownedSecurityPost(t *testing.T, f *ownedAdminDiagnosticFixture, page, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	form.Set(auth.CSRFFormFieldName, csrfProofFromForm(t, page, path))
	r := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: "gofer_session", Value: f.session.Token})
	w := httptest.NewRecorder()
	f.http.ServeHTTP(w, r)
	return w
}

func TestOwnedAdminSecurityRestartAndNativeRevocation(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing-store-%t", missing), func(t *testing.T) {
			f := newOwnedAdminDiagnosticFixture(t)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { listener.Close() })
			host, portText, _ := net.SplitHostPort(listener.Addr().String())
			port, _ := strconv.Atoi(portText)
			if err := f.system.AddPlaintextTransportException(t.Context(), "imap", host, port, "administrator"); err != nil {
				t.Fatal(err)
			}
			if err := f.system.AddPrivateTargetException(t.Context(), "imap", host, port, "administrator"); err != nil {
				t.Fatal(err)
			}
			if _, err := f.system.Write().Exec(`UPDATE users SET status='active' WHERE id='bob'; UPDATE sessions SET step_up_at=CURRENT_TIMESTAMP,step_up_method='totp' WHERE user_id='administrator'`); err != nil {
				t.Fatal(err)
			}
			if err := f.h.userAccounts.UpdateAccount(t.Context(), "alice", f.accounts["alice"].ID, &models.CreateAccountRequest{Provider: "imap", EmailAddress: "alice@example.com", DisplayName: "alice", IMAPHost: host, IMAPPort: port, IMAPTLSMode: "plaintext", SMTPHost: "smtp.example.com", Username: "alice", Password: "alice-secret", AuthMethod: "plain"}); err != nil {
				t.Fatal(err)
			}
			if err := f.h.withUserDB(t.Context(), "alice", func(db *storage.DB) error { _, err := db.Write().Exec(`UPDATE folders SET uid_validity=1`); return err }); err != nil {
				t.Fatal(err)
			}
			// Re-adding an existing permission restarts affected owned sessions.
			started := make(chan struct{})
			serviceDone := make(chan error, 1)
			go func() {
				serviceDone <- f.h.userIMAP.RunAccountService(t.Context(), "alice", f.accounts["alice"].ID, mail.AccountServiceContacts, time.Minute, func(ctx context.Context) error { close(started); <-ctx.Done(); return ctx.Err() })
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("owned service did not start")
			}
			post := ownedServerExceptionChange(t, f, policy.MailUnencryptedServers, url.Values{"op": {"add"}, "protocol": {"imap"}, "host": {host}, "port": {portText}})
			if post.Code != 303 || adminFlashFailed(t, post) {
				t.Fatal("add permission", post.Code, post.Header())
			}
			select {
			case err := <-serviceDone:
				if !errors.Is(err, context.Canceled) {
					t.Fatal("old session not canceled", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("add did not restart owned session")
			}
			connected, disconnected := make(chan struct{}), make(chan struct{})
			serverDone := make(chan struct{})
			go func() {
				defer close(serverDone)
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				fmt.Fprint(conn, "* OK [CAPABILITY IMAP4rev1 AUTH=PLAIN SASL-IR] fixture ready\r\n")
				reader := bufio.NewReader(conn)
				if _, err := reader.ReadString('\n'); err != nil {
					return
				}
				close(connected)
				// Leave native authentication pending until cancellation closes TCP.
				for {
					if _, err := reader.ReadString('\n'); err != nil {
						close(disconnected)
						return
					}
				}
			}()
			t.Cleanup(func() { f.cancel(); listener.Close(); <-serverDone })
			bodyDone := make(chan error, 1)
			go func() { bodyDone <- f.h.userIMAP.RefetchBody(t.Context(), "alice", 1) }()
			select {
			case <-connected:
			case err := <-bodyDone:
				t.Fatal("native body returned before connecting", err)
			case <-time.After(5 * time.Second):
				t.Fatal("native IMAP did not connect")
			}
			bobStarted, bobRelease := make(chan struct{}), make(chan struct{})
			bobDone := make(chan error, 1)
			unlockBob := sync.OnceFunc(func() { close(bobRelease) })
			t.Cleanup(unlockBob)
			go func() {
				bobDone <- f.h.userIMAP.RunAccountService(t.Context(), "bob", f.accounts["bob"].ID, mail.AccountServiceCalendar, time.Minute, func(ctx context.Context) error {
					close(bobStarted)
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-bobRelease:
						return nil
					}
				})
			}()
			select {
			case <-bobStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("other owner held off by native wait")
			}
			if missing {
				var path string
				if err := f.h.withUserDB(t.Context(), "bob", func(db *storage.DB) error { path = db.Path(); return nil }); err != nil {
					t.Fatal(err)
				}
				if err := f.h.withUserDB(t.Context(), "alice", func(*storage.DB) error { return nil }); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			post = ownedServerExceptionChange(t, f, policy.MailUnencryptedServers, url.Values{"op": {"remove"}, "value": {storage.ServerExceptionEntry("imap", host, port)}})
			if post.Code != 303 || adminFlashFailed(t, post) {
				t.Fatal("revocation", post.Code, post.Header())
			}
			if allowed, err := policy.PlaintextTransportAllowed(t.Context(), f.system, "alice", "imap", host, port); err != nil || allowed {
				t.Fatal("central permission survived", allowed, err)
			}
			select {
			case err := <-bodyDone:
				if err == nil {
					t.Fatal("revocation reported native success")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("native session survived revocation")
			}
			select {
			case <-disconnected:
			case <-time.After(5 * time.Second):
				t.Fatal("native connection was not closed")
			}
			if err := f.h.withUserDB(t.Context(), "alice", func(db *storage.DB) error {
				body, err := db.GetEmailBodyForUser(t.Context(), "1", "alice")
				if err == nil && !strings.Contains(string(body), "alice private body") {
					return errors.New("session cancellation lost saved body")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if missing {
				select {
				case err := <-bobDone:
					if !errors.Is(err, context.Canceled) {
						t.Fatal("damaged-store fallback did not cancel sessions", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("fallback session survived")
				}
			} else {
				select {
				case err := <-bobDone:
					t.Fatal("unrelated owner canceled", err)
				default:
				}
				unlockBob()
				if err := <-bobDone; err != nil {
					t.Fatal(err)
				}
				// No replacement job is scheduled by revocation. Explicit retries
				// must reject the now-unapproved plaintext endpoint before dialing.
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if err := f.h.userIMAP.RefetchBody(ctx, "alice", 1); err == nil {
					t.Fatal("new request bypassed revoked policy")
				}
			}
		})
	}
}

func TestOwnedAdminSecurityShutdownPreventsPolicyMutation(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`UPDATE sessions SET step_up_at=CURRENT_TIMESTAMP,step_up_method='totp' WHERE user_id='administrator'`); err != nil {
		t.Fatal(err)
	}
	if err := f.system.AddPlaintextTransportException(t.Context(), "imap", "mail.lab.test", 143, "administrator"); err != nil {
		t.Fatal(err)
	}
	path := views.AdminPolicySettingPath(policy.MailUnencryptedServers.Key)
	dialog := f.request(path)
	if dialog.Code != 200 {
		t.Fatal(dialog.Code, dialog.Body.String())
	}
	ctx, cancel := context.WithCancel(t.Context())
	f.h.userStorageContext = ctx
	cancel()
	response := ownedSecurityPost(t, f, dialog.Body.String(), path, url.Values{"op": {"remove"}, "value": {"imap://mail.lab.test:143"}, "confirm_policy_impact": {"1"}})
	if response.Code == 303 && !adminFlashFailed(t, response) {
		t.Fatal("shutdown accepted revocation", response.Header())
	}
	if allowed, err := policy.PlaintextTransportAllowed(t.Context(), f.system, "", "imap", "mail.lab.test", 143); err != nil || !allowed {
		t.Fatal("shutdown changed central policy", allowed, err)
	}
}

func TestOwnedAdminSecurityAddsHTTPPlaintextException(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`UPDATE sessions SET step_up_at=CURRENT_TIMESTAMP,step_up_method='totp' WHERE user_id='administrator'`); err != nil {
		t.Fatal(err)
	}
	post := ownedServerExceptionChange(t, f, policy.MailUnencryptedServers, url.Values{"op": {"add"}, "protocol": {"http"}, "host": {"jmap.lab.test"}, "port": {"8080"}})
	if post.Code != 303 || adminFlashFailed(t, post) {
		t.Fatal("add HTTP plaintext exception", post.Code, post.Header())
	}
	if allowed, err := policy.PlaintextTransportAllowed(t.Context(), f.system, "alice", "http", "jmap.lab.test", 8080); err != nil || !allowed {
		t.Fatalf("HTTP plaintext allowed = %v, %v", allowed, err)
	}

	// A server the setting can't hold is refused in the dialog, which keeps
	// what was typed.
	post = ownedServerExceptionChange(t, f, policy.MailUnencryptedServers, url.Values{"op": {"add"}, "protocol": {"ftp"}, "host": {"jmap.lab.test"}, "port": {"21"}})
	if post.Code == 303 && !adminFlashFailed(t, post) {
		t.Fatal("unknown protocol accepted", post.Code, post.Header())
	}
	if allowed, _ := policy.PlaintextTransportAllowed(t.Context(), f.system, "alice", "ftp", "jmap.lab.test", 21); allowed {
		t.Fatal("an FTP server was allowed")
	}
}

// In managed mode the exception list reads each user's accounts; a JMAP
// account is listed under the HTTP exception for its session URL's server,
// and an HTTPS exception on the same host and port matches no IMAP account.
func TestOwnedAdminSecurityListsJMAPAccounts(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`UPDATE users SET status='active' WHERE id='bob'`); err != nil {
		t.Fatal(err)
	}
	setTestAccountType(t, f.h, "alice", f.accounts["alice"].ID, "jmap")
	if err := f.h.userAccounts.UpdateAccount(t.Context(), "alice", f.accounts["alice"].ID, &models.CreateAccountRequest{Provider: "jmap", EmailAddress: "robin@example.test", JMAPSessionURL: "http://jmap.lab.test:8080/.well-known/jmap", Username: "robin@example.test", Password: "robin-secret"}); err != nil {
		t.Fatal(err)
	}
	if err := f.h.userAccounts.UpdateAccount(t.Context(), "bob", f.accounts["bob"].ID, &models.CreateAccountRequest{Provider: "imap", EmailAddress: "sam@example.test", IMAPHost: "jmap.lab.test", IMAPPort: 8443, IMAPTLSMode: "tls", Username: "sam", Password: "sam-secret", AuthMethod: "plain"}); err != nil {
		t.Fatal(err)
	}
	if err := f.system.AddPlaintextTransportException(t.Context(), "http", "jmap.lab.test", 8080, "administrator"); err != nil {
		t.Fatal(err)
	}
	if err := f.system.AddPrivateTargetException(t.Context(), "https", "jmap.lab.test", 8443, "administrator"); err != nil {
		t.Fatal(err)
	}
	items, err := f.admin.mailSecurityExceptions(auth.ContextWithUser(t.Context(), &auth.User{ID: "administrator", AuthVersion: 1}))
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, item := range items {
		for _, account := range item.Accounts {
			listed = append(listed, item.Kind+" "+account.Email)
		}
	}
	if got := strings.Join(listed, ", "); got != models.MailSecurityExceptionPlaintextTransport+" robin@example.test" {
		t.Errorf("accounts listed under the exceptions = %q, want only the JMAP account under its HTTP exception", got)
	}
}
