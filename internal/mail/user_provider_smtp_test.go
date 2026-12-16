package mail

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"net"
	stdmail "net/mail"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	mailtransport "github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

const outlookSMTPAccepted = "235 2.7.0 Authentication successful\r\n"

// fakeOutlookSMTP speaks as much of Microsoft's SMTP server as a send needs:
// STARTTLS, AUTH XOAUTH2 and one message.
type fakeOutlookSMTP struct {
	authReply string
	// drop closes the connection "after-354", once DATA is answered, or
	// "before-final", once the message is read and before its reply.
	drop string

	mu          sync.Mutex
	connections int
	commands    []string
	authOverTLS bool
	user, token string
	data        string
}

func startFakeOutlookSMTP(t *testing.T, authReply, drop string) *fakeOutlookSMTP {
	t.Helper()
	server, roots := outlookSMTPTestCertificate(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	fake := &fakeOutlookSMTP{authReply: authReply, drop: drop}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go fake.serve(conn, server)
		}
	}()
	prior := outlookSMTPServer
	outlookSMTPServer = models.AccountConfig{SMTPHost: "127.0.0.1", SMTPPort: listener.Addr().(*net.TCPAddr).Port, SMTPTLSMode: mailtransport.TLSModeStartTLS, SMTPAllowPrivate: true, SMTPRootCAs: roots, AuthMethod: "oauth2"}
	t.Cleanup(func() { outlookSMTPServer = prior })
	return fake
}

func (f *fakeOutlookSMTP) record(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeOutlookSMTP) serve(plain net.Conn, config *tls.Config) {
	defer plain.Close()
	f.record(func() { f.connections++ })
	var conn net.Conn = plain
	reader := bufio.NewReader(conn)
	reply := func(text string) bool {
		_, err := io.WriteString(conn, text)
		return err == nil
	}
	if !reply("220 fake.outlook.test ESMTP\r\n") {
		return
	}
	encrypted := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		command := strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(command)
		if strings.HasPrefix(upper, "AUTH XOAUTH2 ") {
			raw, _ := base64.StdEncoding.DecodeString(command[len("AUTH XOAUTH2 "):])
			fields := strings.Split(string(raw), "\x01")
			f.record(func() {
				f.commands = append(f.commands, "AUTH XOAUTH2")
				f.authOverTLS = encrypted
				f.user = strings.TrimPrefix(fields[0], "user=")
				if len(fields) > 1 {
					f.token = strings.TrimPrefix(fields[1], "auth=Bearer ")
				}
			})
			if !reply(f.authReply) {
				return
			}
			continue
		}
		f.record(func() { f.commands = append(f.commands, command) })
		switch {
		case strings.HasPrefix(upper, "EHLO ") && !encrypted:
			if !reply("250-fake.outlook.test\r\n250-SIZE 157286400\r\n250 STARTTLS\r\n") {
				return
			}
		case strings.HasPrefix(upper, "EHLO "):
			if !reply("250-fake.outlook.test\r\n250-SIZE 157286400\r\n250 AUTH LOGIN XOAUTH2\r\n") {
				return
			}
		case upper == "STARTTLS":
			if !reply("220 2.0.0 SMTP server ready\r\n") {
				return
			}
			secure := tls.Server(plain, config)
			if secure.Handshake() != nil {
				return
			}
			conn, reader, encrypted = secure, bufio.NewReader(secure), true
		case command == "*":
			if !reply("501 5.5.2 Cannot decode response\r\n") {
				return
			}
		case strings.HasPrefix(upper, "MAIL FROM:"), strings.HasPrefix(upper, "RCPT TO:"):
			if !reply("250 2.1.0 OK\r\n") {
				return
			}
		case upper == "DATA":
			if !reply("354 Start mail input; end with <CRLF>.<CRLF>\r\n") || f.drop == "after-354" {
				return
			}
			var data strings.Builder
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if line == ".\r\n" {
					break
				}
				data.WriteString(line)
			}
			f.record(func() { f.data = data.String() })
			if f.drop == "before-final" || !reply("250 2.0.0 OK queued\r\n") {
				return
			}
		case upper == "QUIT":
			reply("221 2.0.0 Service closing transmission channel\r\n")
			return
		default:
			if !reply("500 5.5.1 Unrecognized command\r\n") {
				return
			}
		}
	}
}

func (f *fakeOutlookSMTP) saw(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, command := range f.commands {
		if strings.HasPrefix(strings.ToUpper(command), prefix) {
			count++
		}
	}
	return count
}

func (f *fakeOutlookSMTP) connectionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connections
}

func (f *fakeOutlookSMTP) commandList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.commands)
}

func outlookSMTPTestCertificate(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "fake.outlook.test"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}, roots
}

// grantOutlookSMTP reconnects owner's account with a grant that allows
// sending over SMTP, under Graph's name as a device sign-in records it.
func grantOutlookSMTP(t *testing.T, f *userOutlookFixture, owner, access, refresh string) {
	t.Helper()
	expiry := time.Now().Add(time.Hour)
	if err := f.credentials.UpsertForUser(t.Context(), owner, f.ids[owner], "microsoft", "same-subject", access, refresh, "Bearer", &expiry, userOutlookScopes+" https://graph.microsoft.com/SMTP.Send"); err != nil {
		t.Fatal(err)
	}
}

var outlookSMTPRecipients = []string{"alex@mail.test", "hidden@mail.test"}

func outlookSMTPMIME(t *testing.T, owner string) []byte {
	t.Helper()
	raw, err := message.BuildMIMEMessageForGraph(&message.OutgoingMessage{
		MessageID: "<smtp-send@mail.test>", FromEmail: owner + "@mail.test", Subject: "Plans", TextBody: owner + " private body",
		To: []*stdmail.Address{{Address: "alex@mail.test"}}, Bcc: []*stdmail.Address{{Address: "hidden@mail.test"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func sendOutlook(t *testing.T, f *userOutlookFixture, owner string) (UserProviderSendResult, error) {
	return sendOutlookWith(t, f, owner, outlookSMTPRecipients, nil)
}

// sendOutlookWith sends owner's message to recipients through the account's
// scope as change leaves it.
func sendOutlookWith(t *testing.T, f *userOutlookFixture, owner string, recipients []string, change func(*userIMAPScope)) (UserProviderSendResult, error) {
	var result UserProviderSendResult
	err := f.worker.operation(t.Context(), owner, f.ids[owner], 0, manualSyncTimeout, func(ctx context.Context) error {
		scope, err := f.worker.snapshot(ctx, owner, f.ids[owner])
		if err != nil {
			return err
		}
		if change != nil {
			change(scope)
		}
		result = (&UserProviderMail{scope: scope, lifetime: ctx}).Send(ctx, owner+"@mail.test", recipients, outlookSMTPMIME(t, owner))
		return nil
	})
	return result, err
}

// graphRequests counts owner's Graph requests other than token refreshes.
func graphRequests(a *routedOutlookAPI, owner string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	count := 0
	for key, calls := range a.calls {
		if strings.HasPrefix(key, owner+"|") && key != owner+"|/token" {
			count += calls
		}
	}
	return count
}

func TestOutlookSendGoesOverSMTPWhenGranted(t *testing.T) {
	f := newUserOutlookFixture(t)
	grantOutlookSMTP(t, f, "alice", "alice-access", "alice-refresh")
	smtp := startFakeOutlookSMTP(t, outlookSMTPAccepted, "")
	result, err := sendOutlook(t, f, "alice")
	if err != nil || result.Error != nil || result.Outcome != models.SendSuccess {
		t.Fatalf("send = %+v, %v; want success", result, err)
	}
	smtp.mu.Lock()
	user, token, overTLS, data, commands := smtp.user, smtp.token, smtp.authOverTLS, smtp.data, slices.Clone(smtp.commands)
	smtp.mu.Unlock()
	if user != "alice@mail.test" || token != "alice-smtp" || !overTLS {
		t.Fatalf("AUTH XOAUTH2 user=%q token=%q over TLS=%v; want the address and the SMTP token, after STARTTLS", user, token, overTLS)
	}
	if smtp.saw("STARTTLS") != 1 || smtp.saw("MAIL FROM:<ALICE@MAIL.TEST>") != 1 || smtp.saw("RCPT TO:<ALEX@MAIL.TEST>") != 1 || smtp.saw("RCPT TO:<HIDDEN@MAIL.TEST>") != 1 || smtp.saw("DATA") != 1 {
		t.Fatalf("SMTP commands = %q", commands)
	}
	if !strings.Contains(data, "alice private body") || !strings.Contains(data, "<smtp-send@mail.test>") {
		t.Fatalf("SMTP message = %q, want the MIME", data)
	}
	if strings.Contains(strings.ToLower(data), "bcc") || strings.Contains(data, "hidden@mail.test") {
		t.Fatalf("SMTP message shows its Bcc to every recipient: %q", data)
	}
	// Microsoft files the Sent copy of an SMTP send itself.
	if n := graphRequests(f.api, "alice"); n != 0 || smtp.connectionCount() != 1 {
		t.Fatalf("Graph requests = %d, SMTP connections = %d; want none and one", n, smtp.connectionCount())
	}
}

func TestOutlookSendStaysOnGraphWithoutSMTPGrant(t *testing.T) {
	f := newUserOutlookFixture(t)
	smtp := startFakeOutlookSMTP(t, outlookSMTPAccepted, "")
	result, err := sendOutlook(t, f, "alice")
	if err != nil || result.Error != nil || result.Outcome != models.SendSuccess {
		t.Fatalf("send = %+v, %v; want success", result, err)
	}
	if f.api.count("alice", "/me/sendMail") != 1 || smtp.connectionCount() != 0 || f.api.count("alice", "/token") != 0 {
		t.Fatalf("Graph sends = %d, SMTP connections = %d, token refreshes = %d; want Graph alone", f.api.count("alice", "/me/sendMail"), smtp.connectionCount(), f.api.count("alice", "/token"))
	}
}

// Microsoft's 5.7.139 says SMTP sign-in is turned off for the tenant, which
// Graph still delivers for.
func TestOutlookSendFallsBackToGraphWhenSMTPAuthIsRefused(t *testing.T) {
	for _, reply := range []string{"535 5.7.139 Authentication unsuccessful, SmtpClientAuthentication is disabled for the Tenant.\r\n", "554 5.7.139 Authentication unsuccessful, SmtpClientAuthentication is disabled for the Mailbox.\r\n"} {
		t.Run(reply[:3], func(t *testing.T) {
			f := newUserOutlookFixture(t)
			grantOutlookSMTP(t, f, "alice", "alice-access", "alice-refresh")
			smtp := startFakeOutlookSMTP(t, reply, "")
			result, err := sendOutlook(t, f, "alice")
			if err != nil || result.Error != nil || result.Outcome != models.SendSuccess {
				t.Fatalf("send = %+v, %v; want success through Graph", result, err)
			}
			if smtp.saw("AUTH XOAUTH2") != 1 || smtp.saw("MAIL FROM") != 0 || smtp.saw("DATA") != 0 {
				t.Fatalf("SMTP commands after a refused sign-in: %q", smtp.commandList())
			}
			if f.api.count("alice", "/me/sendMail") != 1 {
				t.Fatalf("Graph sends = %d, want 1", f.api.count("alice", "/me/sendMail"))
			}
		})
	}
}

// Any other refusal fails the send for good, and visibly: Graph would accept
// a personal account's message and then bounce it (550 5.7.501).
func TestOutlookSMTPAuthRefusalIsPermanent(t *testing.T) {
	for name, reply := range map[string]string{
		"bad token":        "535 5.7.3 Authentication unsuccessful\r\n",
		"no enhanced code": "535 Authentication failed\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newUserOutlookFixture(t)
			grantOutlookSMTP(t, f, "alice", "alice-access", "alice-refresh")
			smtp := startFakeOutlookSMTP(t, reply, "")
			result, err := sendOutlook(t, f, "alice")
			if err != nil || result.Error == nil || result.Outcome != models.SendFailed || result.Retryable {
				t.Fatalf("send = %+v, %v; want a permanent failure", result, err)
			}
			if smtp.saw("MAIL FROM") != 0 || graphRequests(f.api, "alice") != 0 {
				t.Fatalf("SMTP commands %q, Graph requests %d; want nothing sent", smtp.commandList(), graphRequests(f.api, "alice"))
			}
		})
	}
}

// A temporary refusal at AUTH is tried again later on SMTP: nothing was
// sent, and Microsoft did not say SMTP is off.
func TestOutlookSMTPTemporaryAuthFailureIsRetryable(t *testing.T) {
	for _, reply := range []string{"454 4.7.0 Temporary authentication failure\r\n", "421 4.3.2 Service not available\r\n"} {
		t.Run(reply[:3], func(t *testing.T) {
			f := newUserOutlookFixture(t)
			grantOutlookSMTP(t, f, "alice", "alice-access", "alice-refresh")
			smtp := startFakeOutlookSMTP(t, reply, "")
			result, err := sendOutlook(t, f, "alice")
			if err != nil || result.Error == nil || result.Outcome != models.SendFailed || !result.Retryable {
				t.Fatalf("send = %+v, %v; want a retryable failure", result, err)
			}
			if smtp.saw("MAIL FROM") != 0 || f.api.count("alice", "/me/sendMail") != 0 {
				t.Fatalf("SMTP commands %q, Graph sends %d; want nothing sent", smtp.commandList(), f.api.count("alice", "/me/sendMail"))
			}
		})
	}
}

func TestOutlookSMTPDropAfterDataIsAmbiguous(t *testing.T) {
	for _, drop := range []string{"after-354", "before-final"} {
		t.Run(drop, func(t *testing.T) {
			f := newUserOutlookFixture(t)
			grantOutlookSMTP(t, f, "alice", "alice-access", "alice-refresh")
			smtp := startFakeOutlookSMTP(t, outlookSMTPAccepted, drop)
			result, err := sendOutlook(t, f, "alice")
			if err != nil || result.Outcome != models.SendAmbiguous || result.Error == nil {
				t.Fatalf("send = %+v, %v; want ambiguous", result, err)
			}
			if smtp.connectionCount() != 1 || smtp.saw("DATA") != 1 || f.api.count("alice", "/me/sendMail") != 0 {
				t.Fatalf("SMTP connections %d, DATA %d, Graph sends %d; want the one attempt alone", smtp.connectionCount(), smtp.saw("DATA"), f.api.count("alice", "/me/sendMail"))
			}
		})
	}
}

func TestOutlookSMTPTokenRaceIsRetryable(t *testing.T) {
	f := newUserOutlookFixture(t)
	grantOutlookSMTP(t, f, "alice", "alice-access", "alice-refresh")
	smtp := startFakeOutlookSMTP(t, outlookSMTPAccepted, "")
	block := f.api.stopAt("alice", "/token")
	defer block.unblock()
	type sent struct {
		result UserProviderSendResult
		err    error
	}
	done := make(chan sent, 1)
	go func() {
		result, err := sendOutlook(t, f, "alice")
		done <- sent{result, err}
	}()
	select {
	case <-block.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the SMTP token refresh did not begin")
	}
	// The account is reconnected while its old grant is being refreshed.
	grantOutlookSMTP(t, f, "alice", "alice-reconnected", "alice-new-refresh")
	block.unblock()
	var got sent
	select {
	case got = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the send did not finish")
	}
	if got.err != nil || !errors.Is(got.result.Error, mailauth.ErrMailboxAuthorizationChanged) || !got.result.Retryable || got.result.Outcome != models.SendFailed {
		t.Fatalf("send = %+v, %v; want a retryable authorization change", got.result, got.err)
	}
	if smtp.connectionCount() != 0 || f.api.count("alice", "/me/sendMail") != 0 {
		t.Fatalf("SMTP connections %d, Graph sends %d; want no mail sent", smtp.connectionCount(), f.api.count("alice", "/me/sendMail"))
	}
}

// The message is checked before the SMTP token is refreshed, which rotates
// the refresh token; a grant without SMTP still goes to Graph ahead of the
// checks, as before Gofer sent over SMTP.
func TestOutlookSMTPChecksTheMessageBeforeTheToken(t *testing.T) {
	f := newUserOutlookFixture(t)
	smtp := startFakeOutlookSMTP(t, outlookSMTPAccepted, "")
	if result, err := sendOutlookWith(t, f, "alice", nil, nil); err != nil || result.Outcome != models.SendSuccess || f.api.count("alice", "/me/sendMail") != 1 {
		t.Fatalf("send of a grant without SMTP and no recipients = %+v, %v; want Graph", result, err)
	}
	grantOutlookSMTP(t, f, "alice", "alice-access", "alice-refresh")
	result, err := sendOutlookWith(t, f, "alice", nil, nil)
	if err != nil || result.Error == nil || result.Outcome != models.SendFailed || result.Retryable {
		t.Fatalf("send with no recipients = %+v, %v; want a permanent failure", result, err)
	}
	if f.api.count("alice", "/token") != 0 || smtp.connectionCount() != 0 || f.api.count("alice", "/me/sendMail") != 1 {
		t.Fatalf("token refreshes %d, SMTP connections %d, Graph sends %d; want none, none and the first", f.api.count("alice", "/token"), smtp.connectionCount(), f.api.count("alice", "/me/sendMail"))
	}
}

// Credentials that can sign in to Graph and not to SMTP fail the send
// rather than send through Graph, where a personal account's message
// bounces.
func TestOutlookSendWithoutSMTPCredentialsFails(t *testing.T) {
	f := newUserOutlookFixture(t)
	grantOutlookSMTP(t, f, "alice", "alice-access", "alice-refresh")
	smtp := startFakeOutlookSMTP(t, outlookSMTPAccepted, "")
	graphOnly := func(scope *userIMAPScope) {
		scope.tokens = struct {
			TokenProvider
			graphMailTokenProvider
		}{scope.tokens, scope.tokens.(graphMailTokenProvider)}
	}
	result, err := sendOutlookWith(t, f, "alice", outlookSMTPRecipients, graphOnly)
	if err != nil || result.Error == nil || !strings.Contains(result.Error.Error(), "SMTP credentials") || result.Outcome != models.SendFailed {
		t.Fatalf("send = %+v, %v; want a failure for want of SMTP credentials", result, err)
	}
	if f.api.count("alice", "/me/sendMail") != 0 || smtp.connectionCount() != 0 {
		t.Fatalf("Graph sends %d, SMTP connections %d; want nothing sent", f.api.count("alice", "/me/sendMail"), smtp.connectionCount())
	}
}

// unreadableSMTPGrant is credentials whose grant read fails with failure.
type unreadableSMTPGrant struct {
	TokenProvider
	smtpTokenProvider
	failure error
}

func (u unreadableSMTPGrant) MicrosoftNeedsSMTPConsentForAccount(context.Context, string) (bool, error) {
	return false, u.failure
}

// A grant that cannot be read sends nothing, by either route, and is tried
// again no earlier than the time its failure names, as the account's other
// retryable failures are.
func TestOutlookSMTPGrantReadFailureIsRetryable(t *testing.T) {
	f := newUserOutlookFixture(t)
	grantOutlookSMTP(t, f, "alice", "alice-access", "alice-refresh")
	smtp := startFakeOutlookSMTP(t, outlookSMTPAccepted, "")
	retryAt := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
	failure := &providerAPIError{StatusCode: 503, RetryAt: retryAt}
	var scope *userIMAPScope
	result, err := sendOutlookWith(t, f, "alice", outlookSMTPRecipients, func(s *userIMAPScope) {
		scope = s
		s.tokens = unreadableSMTPGrant{s.tokens, s.tokens.(smtpTokenProvider), failure}
	})
	if err != nil || !errors.Is(result.Error, failure) || !result.Retryable || result.Outcome != models.SendFailed {
		t.Fatalf("send = %+v, %v; want a retryable failure", result, err)
	}
	if !scope.retryAt.Equal(retryAt) {
		t.Fatalf("retry at %v, want %v", scope.retryAt, retryAt)
	}
	if graphRequests(f.api, "alice") != 0 || f.api.count("alice", "/token") != 0 || smtp.connectionCount() != 0 {
		t.Fatalf("Graph requests %d, token refreshes %d, SMTP connections %d; want nothing", graphRequests(f.api, "alice"), f.api.count("alice", "/token"), smtp.connectionCount())
	}
}
