package imap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// Gofer speaks the STARTTLS exchange itself instead of leaving it to go-imap,
// which starts TLS inside itself, beneath quirksConn. Doing it here puts the
// filter above TLS, so STARTTLS accounts get its fixes too.

// startTLSTag tags the STARTTLS command, the only one sent before TLS.
const startTLSTag = "S1"

// startTLSLineLimit bounds a line read before TLS. A greeting with a long
// capability list fits many times over.
const startTLSLineLimit = 16 << 10

// startTLSGreeting is what go-imap reads first on the encrypted connection.
// The server sends no greeting after STARTTLS, and go-imap expects one. It
// names no capabilities, so go-imap asks for them again over TLS rather than
// trusting the ones sent before it (RFC 3501 section 6.2.1).
var startTLSGreeting = []byte("* OK TLS started\r\n")

var (
	errStartTLSPreauth    = errors.New("server signed in before TLS started (PREAUTH)")
	errStartTLSEarlyBytes = errors.New("server sent data between accepting STARTTLS and starting TLS")
)

// startTLS reads the server's greeting, asks for TLS with STARTTLS and starts
// it, checking the certificate as config says. It refuses a server that signs
// in before TLS, refuses STARTTLS, or sends anything between accepting it and
// starting TLS, which an attacker on the network could have put there. It
// returns the encrypted connection, which yields a greeting first; on an
// error, conn is closed.
func startTLS(ctx context.Context, conn net.Conn, config *tls.Config, timeout time.Duration) (net.Conn, error) {
	if timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}
	if err := startTLSExchange(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	tlsConn, err := tlsHandshake(ctx, conn, config, timeout)
	if err != nil {
		return nil, err
	}
	return &greetedConn{Conn: tlsConn, greeting: startTLSGreeting}, nil
}

// startTLSExchange runs the plaintext part of STARTTLS, up to where TLS can
// start on conn.
func startTLSExchange(conn net.Conn) error {
	r := bufio.NewReaderSize(conn, startTLSLineLimit)
	greeting, err := readStartTLSLine(r)
	if err != nil {
		return fmt.Errorf("read greeting: %w", err)
	}
	switch status, text := responseStatus(greeting, "*"); {
	case bytes.EqualFold(status, []byte("OK")):
	case bytes.EqualFold(status, []byte("PREAUTH")):
		return errStartTLSPreauth
	default:
		return fmt.Errorf("unexpected greeting: %s", text)
	}
	if _, err := io.WriteString(conn, startTLSTag+" STARTTLS\r\n"); err != nil {
		return fmt.Errorf("send STARTTLS: %w", err)
	}
	for {
		line, err := readStartTLSLine(r)
		if err != nil {
			return fmt.Errorf("read STARTTLS reply: %w", err)
		}
		if untagged, _ := responseStatus(line, "*"); untagged != nil {
			// Untagged data, such as capabilities, means nothing before TLS.
			continue
		}
		status, text := responseStatus(line, startTLSTag)
		if status == nil {
			return fmt.Errorf("unexpected reply to STARTTLS: %s", text)
		}
		if !bytes.EqualFold(status, []byte("OK")) {
			return fmt.Errorf("server refused STARTTLS: %s", text)
		}
		break
	}
	if r.Buffered() > 0 {
		return errStartTLSEarlyBytes
	}
	return nil
}

// readStartTLSLine reads one line, without its line break.
func readStartTLSLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, errors.New("line too long")
	}
	if err != nil {
		return nil, err
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	return bytes.TrimSuffix(line, []byte("\r")), nil
}

// responseStatus returns the status word of a response tagged tag, and the
// line as text for errors; the status is nil for a line with another tag.
func responseStatus(line []byte, tag string) (status []byte, text string) {
	text = string(line)
	rest, ok := bytes.CutPrefix(line, []byte(tag+" "))
	if !ok {
		return nil, text
	}
	status, _, _ = bytes.Cut(rest, []byte(" "))
	return status, text
}

// greetedConn returns greeting before what the connection reads.
type greetedConn struct {
	net.Conn
	greeting []byte
}

func (c *greetedConn) Read(p []byte) (int, error) {
	if len(c.greeting) > 0 {
		n := copy(p, c.greeting)
		c.greeting = c.greeting[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}
