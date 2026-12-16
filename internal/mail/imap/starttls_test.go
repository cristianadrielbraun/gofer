package imap

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// testServerCertificate is a certificate for 127.0.0.1 and a pool that
// trusts it.
func testServerCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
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
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, roots
}

// startSTARTTLSServer answers one connection: before TLS it offers STARTTLS
// and records what the client sends in plain, then it starts TLS and serves
// caps like startScriptedIMAPServer.
func startSTARTTLSServer(t *testing.T, caps string) (*models.AccountConfig, *imapclient.Options, *commandRecorder, *commandRecorder) {
	t.Helper()
	cert, roots := testServerCertificate(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	plain, encrypted := &commandRecorder{}, &commandRecorder{}
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// Capabilities before TLS that must not count after it.
		_, _ = io.WriteString(conn, "* OK [CAPABILITY IMAP4rev1 STARTTLS LOGINDISABLED] ready\r\n")
		line, err := readLine(conn)
		if err != nil {
			return
		}
		_, _ = plain.write([]byte(line))
		tag, _, _ := strings.Cut(line, " ")
		_, _ = io.WriteString(conn, tag+" OK Begin TLS negotiation now\r\n")
		tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
		if err := tlsConn.Handshake(); err != nil {
			return
		}
		serveScriptedIMAP(tlsConn, caps, encrypted)
	}()
	host, portString, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(portString)
	cfg := &models.AccountConfig{
		AccountID: "acc", IMAPHost: host, IMAPAllowPrivate: true, IMAPPort: port,
		IMAPTLSMode: "starttls", AuthMethod: "plain", Username: "alex@example.com",
	}
	return cfg, &imapclient.Options{TLSConfig: &tls.Config{RootCAs: roots}}, plain, encrypted
}

// readLine reads one line a byte at a time, so that nothing after it is
// taken from the connection.
func readLine(conn net.Conn) (string, error) {
	var line []byte
	b := make([]byte, 1)
	for {
		if _, err := conn.Read(b); err != nil {
			return "", err
		}
		line = append(line, b[0])
		if b[0] == '\n' {
			return string(line), nil
		}
	}
}

// Over STARTTLS too, a server that offers IMAP4rev1 and IMAP4rev2 gets a
// folder name with "ü" in modified UTF-7. The client asks for the
// capabilities again once TLS is on and sends nothing but STARTTLS before.
func TestSTARTTLSFolderNamesGoAsTheServerReadsThem(t *testing.T) {
	cfg, options, plain, encrypted := startSTARTTLSServer(t, "IMAP4rev1 IMAP4rev2 AUTH=PLAIN")
	c, err := connectWithContext(context.Background(), cfg, "secret", options)
	if err != nil {
		t.Fatalf("connect over STARTTLS: %v", err)
	}
	_, _ = c.Status("Entwürfe", &imap.StatusOptions{NumMessages: true}).Wait()
	_ = c.Close()

	if got := plain.String(); strings.Count(got, "\n") != 1 || !strings.HasSuffix(got, " STARTTLS\r\n") {
		t.Fatalf("sent before TLS:\n%s", got)
	}
	sent := encrypted.String()
	if !strings.Contains(sent, " CAPABILITY\r\n") || !strings.Contains(sent, " AUTHENTICATE PLAIN") {
		t.Fatalf("client did not ask for the capabilities over TLS before signing in:\n%s", sent)
	}
	if !strings.Contains(sent, `"Entw&APw-rfe"`) || strings.Contains(sent, "Entwürfe") {
		t.Fatalf("client sent:\n%s\nwant the folder name in modified UTF-7", sent)
	}
}

// startTLSAgainst runs the plaintext part of STARTTLS against a server played
// by serve, and returns its error and what the client sent.
func startTLSAgainst(t *testing.T, serve func(server net.Conn)) (error, string) {
	t.Helper()
	client, server := net.Pipe()
	sent := make(chan string, 1)
	go func() {
		serve(server)
		// Whatever the client sends after the script, until it closes.
		rest, _ := io.ReadAll(server)
		sent <- string(rest)
	}()
	err := startTLSExchange(client)
	_ = client.Close()
	return err, <-sent
}

func TestSTARTTLSRefusesASignInBeforeTLS(t *testing.T) {
	err, sent := startTLSAgainst(t, func(server net.Conn) {
		_, _ = io.WriteString(server, "* PREAUTH [CAPABILITY IMAP4rev1] Logged in as alex\r\n")
	})
	if !errors.Is(err, errStartTLSPreauth) {
		t.Fatalf("error = %v, want PREAUTH refused", err)
	}
	if sent != "" {
		t.Fatalf("client went on to send %q", sent)
	}
}

func TestSTARTTLSRefusedByTheServer(t *testing.T) {
	err, sent := startTLSAgainst(t, func(server net.Conn) {
		_, _ = io.WriteString(server, "* OK ready\r\n")
		if line, _ := readLine(server); line != startTLSTag+" STARTTLS\r\n" {
			t.Errorf("client sent %q", line)
		}
		_, _ = io.WriteString(server, startTLSTag+" NO TLS is not available\r\n")
	})
	if err == nil || !strings.Contains(err.Error(), "refused STARTTLS") {
		t.Fatalf("error = %v, want STARTTLS refused", err)
	}
	if sent != "" {
		t.Fatalf("client went on to send %q in plain", sent)
	}
}

// Bytes after the server's OK and before TLS could come from anyone on the
// network, so the client stops instead of reading them as the server's.
func TestSTARTTLSRefusesBytesBeforeTLS(t *testing.T) {
	err, _ := startTLSAgainst(t, func(server net.Conn) {
		_, _ = io.WriteString(server, "* OK ready\r\n")
		_, _ = readLine(server)
		_, _ = io.WriteString(server, startTLSTag+" OK Begin TLS\r\n* CAPABILITY IMAP4rev1 AUTH=PLAIN\r\n")
	})
	if !errors.Is(err, errStartTLSEarlyBytes) {
		t.Fatalf("error = %v, want early bytes refused", err)
	}
}

func TestSTARTTLSReadsPastUntaggedDataToTheOK(t *testing.T) {
	err, _ := startTLSAgainst(t, func(server net.Conn) {
		_, _ = io.WriteString(server, "* OK [CAPABILITY IMAP4rev1 STARTTLS] ready\r\n")
		_, _ = readLine(server)
		_, _ = io.WriteString(server, "* CAPABILITY IMAP4rev1 STARTTLS\r\n")
		_, _ = io.WriteString(server, startTLSTag+" OK Begin TLS\r\n")
	})
	if err != nil {
		t.Fatalf("error = %v", err)
	}
}

func TestSTARTTLSRefusesOtherReplies(t *testing.T) {
	for _, tt := range []struct{ name, greeting, reply string }{
		{"BYE greeting", "* BYE too many connections\r\n", ""},
		{"reply with another tag", "* OK ready\r\n", "A1 OK done\r\n"},
		{"BAD", "* OK ready\r\n", startTLSTag + " BAD unknown command\r\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err, _ := startTLSAgainst(t, func(server net.Conn) {
				_, _ = io.WriteString(server, tt.greeting)
				if tt.reply == "" {
					return
				}
				_, _ = readLine(server)
				_, _ = io.WriteString(server, tt.reply)
			})
			if err == nil {
				t.Fatal("STARTTLS went on")
			}
		})
	}
}
