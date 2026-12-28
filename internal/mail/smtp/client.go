package smtp

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-sasl"
	smtp "github.com/emersion/go-smtp"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/mail/oauth2sasl"
	mailtransport "github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
)

type Client struct {
	config *models.AccountConfig
	conn   net.Conn
	client *smtp.Client
}

// DeliveryTiming contains the durations and connection usage for one SMTP
// delivery attempt. It is intentionally separate from the delivery result so
// callers can measure the existing one-message-per-connection behavior before
// deciding whether connection reuse is worth the added state machine.
type DeliveryTiming struct {
	ConnectAuth           time.Duration
	Data                  time.Duration
	Total                 time.Duration
	QueueWait             time.Duration
	ConnectionEstablished bool
	MessagesPerConnection int
}

type deliveryError struct {
	err       error
	retryable bool
}

func (e *deliveryError) Error() string { return e.err.Error() }
func (e *deliveryError) Unwrap() error { return e.err }

// mailFromError is the server's answer to MAIL FROM, so a refused sender is
// told apart from a later refusal whose reply happens to name MAIL FROM.
type mailFromError struct{ err error }

func (e *mailFromError) Error() string { return "mail from: " + e.err.Error() }
func (e *mailFromError) Unwrap() error { return e.err }

// authError is the server's answer to AUTH, so a refused sign-in is told
// apart from a refused greeting or STARTTLS, which can carry the same codes.
type authError struct{ err error }

func (e *authError) Error() string { return e.err.Error() }
func (e *authError) Unwrap() error { return e.err }

// IsAuthDisabled reports whether the server refused the sign-in because SMTP
// sign-in is turned off for the mailbox or its tenant: a permanent reply to
// AUTH with Microsoft's enhanced code 5.7.139. Nothing was sent, since MAIL
// FROM comes after it.
// https://learn.microsoft.com/en-us/exchange/clients-and-mobile-in-exchange-online/authenticated-client-smtp-submission
func IsAuthDisabled(err error) bool {
	var auth *authError
	var smtpErr *smtp.SMTPError
	return errors.As(err, &auth) && errors.As(auth.err, &smtpErr) && smtpErr.Code >= 500 && smtpErr.EnhancedCode == smtp.EnhancedCode{5, 7, 139}
}

func markDeliveryError(err error, retryable bool) error {
	if err == nil {
		return nil
	}
	var deliveryErr *deliveryError
	if errors.As(err, &deliveryErr) {
		return err
	}
	return &deliveryError{err: err, retryable: retryable}
}

func classifyPreAcceptanceError(err error) error {
	var smtpErr *smtp.SMTPError
	if errors.As(err, &smtpErr) {
		return markDeliveryError(err, smtpErr.Code/100 == 4)
	}
	return markDeliveryError(err, true)
}

func IsRetryable(err error) bool {
	var deliveryErr *deliveryError
	return errors.As(err, &deliveryErr) && deliveryErr.retryable
}

const (
	connectTimeout         = 15 * time.Second
	setupTimeout           = 30 * time.Second
	commandTimeout         = 30 * time.Second
	submissionTimeout      = 5 * time.Minute
	outgoingMessageTimeout = 5 * time.Minute
)

func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func contextError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}

func deadlineForContext(ctx context.Context, fallback time.Duration) time.Time {
	deadline := time.Now().Add(fallback)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		return ctxDeadline
	}
	return deadline
}

func configureTimeouts(client *smtp.Client) {
	client.CommandTimeout = commandTimeout
	client.SubmissionTimeout = submissionTimeout
}

func NewClient(ctx context.Context, cfg *models.AccountConfig, password string) (*Client, error) {
	tlsMode, err := mailtransport.RequireTLSModeWithPlaintext("SMTP", cfg.SMTPTLSMode, cfg.SMTPAllowPlaintext)
	if err != nil {
		return nil, markDeliveryError(err, false)
	}
	if tlsMode == mailtransport.TLSModePlaintext && !strings.EqualFold(strings.TrimSpace(cfg.AuthMethod), "plain") {
		return nil, markDeliveryError(fmt.Errorf("SMTP OAuth authentication is not allowed over a plaintext connection"), false)
	}
	ctx = nonNilContext(ctx)
	setupCtx, cancelSetup := context.WithTimeout(ctx, setupTimeout)
	defer cancelSetup()
	if err := setupCtx.Err(); err != nil {
		return nil, markDeliveryError(err, true)
	}

	addr := net.JoinHostPort(cfg.SMTPHost, strconv.Itoa(cfg.SMTPPort))
	dialer := &net.Dialer{Timeout: connectTimeout}
	tlsConfig := &tls.Config{
		ServerName: cfg.SMTPHost,
		MinVersion: tls.VersionTLS12,
		RootCAs:    cfg.SMTPRootCAs,
	}

	var conn net.Conn
	var client *smtp.Client

	switch tlsMode {
	case mailtransport.TLSModeImplicit:
		conn, err = dialSMTP(setupCtx, dialer, cfg, addr)
		if err != nil {
			return nil, err
		}
		tlsConn := tls.Client(conn, tlsConfig)
		if err := tlsConn.HandshakeContext(setupCtx); err != nil {
			_ = conn.Close()
			return nil, markDeliveryError(fmt.Errorf("connect to %s: %w", addr, contextError(setupCtx, err)), true)
		}
		conn = tlsConn
		client = smtp.NewClient(conn)

	case mailtransport.TLSModeStartTLS:
		conn, err = dialSMTP(setupCtx, dialer, cfg, addr)
		if err != nil {
			return nil, err
		}
		stopCancellation := context.AfterFunc(setupCtx, func() { _ = conn.Close() })
		defer stopCancellation()
		client, err = startTLS(conn, helloName(conn, cfg.Proxy != nil), tlsConfig)
		if err != nil {
			_ = conn.Close()
			return nil, classifyPreAcceptanceError(fmt.Errorf("starttls: %w", contextError(setupCtx, err)))
		}

	case mailtransport.TLSModePlaintext:
		conn, err = dialSMTP(setupCtx, dialer, cfg, addr)
		if err != nil {
			return nil, err
		}
		client = smtp.NewClient(conn)

	default:
		return nil, markDeliveryError(fmt.Errorf("unsupported SMTP TLS mode %q", tlsMode), false)
	}
	stopCancellation := context.AfterFunc(setupCtx, func() { _ = conn.Close() })
	defer stopCancellation()
	configureTimeouts(client)

	if err := client.Hello(helloName(conn, cfg.Proxy != nil)); err != nil {
		_ = conn.Close()
		return nil, classifyPreAcceptanceError(fmt.Errorf("ehlo: %w", contextError(setupCtx, err)))
	}

	smtpUsername := cfg.SmtpUsername
	if smtpUsername == "" {
		smtpUsername = cfg.Username
	}

	switch cfg.AuthMethod {
	case "oauth2":
		saslClient := oauth2sasl.NewClient(smtpUsername, password)
		err = client.Auth(saslClient)
	default:
		err = authenticatePassword(client, smtpUsername, password, tlsMode)
	}

	if err != nil {
		_ = conn.Close()
		return nil, classifyPreAcceptanceError(&authError{err: fmt.Errorf("authenticate: %w", contextError(setupCtx, err))})
	}

	return &Client{
		config: cfg,
		conn:   conn,
		client: client,
	}, nil
}

// dialSMTP opens the connection through netguard. A refused private server
// won't start working on a retry, so that failure is final.
func dialSMTP(ctx context.Context, dialer *net.Dialer, cfg *models.AccountConfig, addr string) (net.Conn, error) {
	conn, err := netguard.Dial(netguard.WithProxy(ctx, cfg.Proxy), dialer, "smtp", cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPAllowPrivate)
	if err != nil {
		return nil, markDeliveryError(fmt.Errorf("connect to %s: %w", addr, contextError(ctx, err)), !netguard.IsBlocked(err))
	}
	return conn, nil
}

// unknownHelloName is the greeting name when this side's address is unknown
// or must not be told.
const unknownHelloName = "[127.0.0.1]"

// helloName is the name Gofer greets an SMTP server with. Some servers refuse
// "localhost", so it is this side's address on the connection, written the
// way Thunderbird writes it: "[192.0.2.10]" or "[IPv6:2001:db8::10]". Through
// a proxy, that address is the one the proxy keeps from the server, so the
// name is "[127.0.0.1]" instead, as it is when the address is unknown.
func helloName(conn net.Conn, proxied bool) string {
	if proxied {
		return unknownHelloName
	}
	local, ok := conn.LocalAddr().(*net.TCPAddr)
	if !ok {
		return unknownHelloName
	}
	addr := local.AddrPort().Addr().Unmap().WithZone("")
	switch {
	case addr.Is4():
		return "[" + addr.String() + "]"
	case addr.Is6():
		return "[IPv6:" + addr.String() + "]"
	}
	return unknownHelloName
}

// startTLS greets the server as name, switches conn to TLS and returns a
// client on the encrypted connection, ready for Hello. go-smtp's
// NewClientStartTLS always greets as "localhost" before STARTTLS, and some
// servers refuse that, so Gofer speaks this first part itself. Rejected
// replies are *smtp.SMTPError, as go-smtp's own are.
func startTLS(conn net.Conn, name string, config *tls.Config) (*smtp.Client, error) {
	// Cancelling the caller's context closes conn, which ends a read early.
	if err := conn.SetDeadline(time.Now().Add(commandTimeout)); err != nil {
		return nil, err
	}
	reader := textproto.NewReader(bufio.NewReader(conn))
	if _, _, err := reader.ReadResponse(220); err != nil {
		return nil, smtpReplyError(err)
	}
	if _, err := fmt.Fprintf(conn, "EHLO %s\r\n", name); err != nil {
		return nil, err
	}
	_, extensions, err := reader.ReadResponse(250)
	if err != nil {
		return nil, smtpReplyError(err)
	}
	if !advertisesSTARTTLS(extensions) {
		return nil, errors.New("server doesn't support STARTTLS")
	}
	if _, err := io.WriteString(conn, "STARTTLS\r\n"); err != nil {
		return nil, err
	}
	if _, _, err := reader.ReadResponse(220); err != nil {
		return nil, smtpReplyError(err)
	}
	tlsConn := tls.Client(conn, config)
	if err := tlsConn.Handshake(); err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	// go-smtp's client first reads the server's greeting. The server sent it
	// before STARTTLS and doesn't repeat it, so the client is given one.
	return smtp.NewClient(&greetedConn{Conn: tlsConn, reader: io.MultiReader(strings.NewReader("220 TLS started\r\n"), tlsConn)}), nil
}

// greetedConn reads a greeting line before what comes from Conn.
type greetedConn struct {
	net.Conn
	reader io.Reader
}

func (c *greetedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// advertisesSTARTTLS reports whether an EHLO reply lists STARTTLS. Its first
// line is the server's name, and each line after it is one extension.
func advertisesSTARTTLS(reply string) bool {
	lines := strings.Split(reply, "\n")
	for _, line := range lines[1:] {
		if fields := strings.Fields(line); len(fields) > 0 && strings.EqualFold(fields[0], "STARTTLS") {
			return true
		}
	}
	return false
}

// smtpReplyError turns an unexpected reply into the *smtp.SMTPError go-smtp
// returns for one, so classifyPreAcceptanceError can tell 4xx from 5xx.
func smtpReplyError(err error) error {
	var replyErr *textproto.Error
	if errors.As(err, &replyErr) {
		return &smtp.SMTPError{Code: replyErr.Code, Message: replyErr.Msg}
	}
	return err
}

func (c *Client) Send(ctx context.Context, msg *message.OutgoingMessage) (models.SendResult, error) {
	recipients := message.AllRecipients(msg)
	if len(recipients) == 0 {
		return models.SendFailed, markDeliveryError(fmt.Errorf("no recipients"), false)
	}
	mimeData, err := message.BuildMIMEMessage(msg)
	if err != nil {
		return models.SendFailed, markDeliveryError(fmt.Errorf("build mime: %w", err), false)
	}
	return c.SendRaw(ctx, msg.FromEmail, recipients, mimeData)
}

func (c *Client) SendRaw(ctx context.Context, from string, recipients []string, mimeData []byte) (models.SendResult, error) {
	if len(recipients) == 0 {
		return models.SendFailed, markDeliveryError(fmt.Errorf("no recipients"), false)
	}
	ctx = nonNilContext(ctx)
	sendCtx, cancelSend := context.WithTimeout(ctx, outgoingMessageTimeout)
	defer cancelSend()
	if err := sendCtx.Err(); err != nil {
		return models.SendFailed, markDeliveryError(err, true)
	}
	stopCancellation := context.AfterFunc(sendCtx, func() { _ = c.conn.Close() })
	defer stopCancellation()

	messageSize := int64(len(mimeData))
	if maxSize, ok := c.client.MaxMessageSize(); ok && maxSize > 0 && messageSize > int64(maxSize) {
		return models.SendFailed, markDeliveryError(fmt.Errorf("message is %d bytes, but the SMTP server accepts at most %d bytes", messageSize, maxSize), false)
	}

	from, err := message.EnvelopeAddress(from)
	if err != nil {
		return models.SendFailed, markDeliveryError(err, false)
	}
	envelope := make([]string, len(recipients))
	for i, recipient := range recipients {
		if envelope[i], err = message.EnvelopeAddress(recipient); err != nil {
			return models.SendFailed, markDeliveryError(err, false)
		}
	}
	recipients = envelope

	requiresSMTPUTF8 := smtpEnvelopeRequiresUTF8(from, recipients)
	mailOptions := &smtp.MailOptions{
		Size: messageSize,
		UTF8: requiresSMTPUTF8,
	}
	if err := c.client.Mail(from, mailOptions); err != nil {
		mailErr := error(&mailFromError{err: contextError(sendCtx, err)})
		if requiresSMTPUTF8 && strings.Contains(strings.ToLower(mailErr.Error()), "server does not support smtputf8") {
			return models.SendFailed, markDeliveryError(fmt.Errorf("SMTPUTF8 is required for %s, but the server does not advertise SMTPUTF8", smtpUTF8RequirementDescription(from, recipients)), false)
		}
		return models.SendFailed, classifyPreAcceptanceError(mailErr)
	}

	for _, rcpt := range recipients {
		if err := c.client.Rcpt(rcpt, nil); err != nil {
			return models.SendFailed, classifyPreAcceptanceError(fmt.Errorf("rcpt to %s: %w", rcpt, contextError(sendCtx, err)))
		}
	}

	dataw, err := c.client.Data()
	if err != nil {
		return models.SendFailed, classifyPreAcceptanceError(fmt.Errorf("data: %w", contextError(sendCtx, err)))
	}
	if err := c.conn.SetDeadline(deadlineForContext(sendCtx, submissionTimeout)); err != nil {
		_ = c.conn.Close()
		return models.SendFailed, markDeliveryError(fmt.Errorf("set data deadline: %w", contextError(sendCtx, err)), true)
	}

	if _, err := dataw.Write(mimeData); err != nil {
		_ = c.conn.Close()
		return models.SendAmbiguous, fmt.Errorf("write data: %w", contextError(sendCtx, err))
	}

	if err := dataw.Close(); err != nil {
		var smtpErr *smtp.SMTPError
		if errors.As(err, &smtpErr) {
			return models.SendFailed, classifyPreAcceptanceError(fmt.Errorf("close data: %w", contextError(sendCtx, err)))
		}
		return models.SendAmbiguous, fmt.Errorf("close data: %w", contextError(sendCtx, err))
	}

	return models.SendSuccess, nil
}

func (c *Client) sendRawWithTiming(ctx context.Context, from string, recipients []string, mimeData []byte) (models.SendResult, error, DeliveryTiming) {
	startedAt := time.Now()
	result, err := c.SendRaw(ctx, from, recipients, mimeData)
	return result, err, DeliveryTiming{
		Data:                  time.Since(startedAt),
		Total:                 time.Since(startedAt),
		ConnectionEstablished: true,
		MessagesPerConnection: 1,
	}
}

func smtpEnvelopeRequiresUTF8(from string, recipients []string) bool {
	if smtpAddressRequiresUTF8(from) {
		return true
	}
	for _, recipient := range recipients {
		if smtpAddressRequiresUTF8(recipient) {
			return true
		}
	}
	return false
}

func smtpUTF8RequirementDescription(from string, recipients []string) string {
	if smtpAddressRequiresUTF8(from) {
		return "the sender address"
	}
	return "a recipient address"
}

func smtpAddressRequiresUTF8(address string) bool {
	for _, r := range address {
		if r > 127 {
			return true
		}
	}
	return false
}

func (c *Client) Close() error {
	return c.client.Close()
}

func TestConnection(ctx context.Context, cfg *models.AccountConfig, password string) error {
	c, err := NewClient(ctx, cfg, password)
	if err != nil {
		return err
	}
	return c.Close()
}

func SendMessage(ctx context.Context, cfg *models.AccountConfig, password string, msg *message.OutgoingMessage) (models.SendResult, error) {
	c, err := NewClient(ctx, cfg, password)
	if err != nil {
		return models.SendFailed, err
	}
	defer c.Close()

	return c.Send(ctx, msg)
}

func SendRawMessage(ctx context.Context, cfg *models.AccountConfig, password, from string, recipients []string, mimeData []byte) (models.SendResult, error) {
	result, err, _ := SendRawMessageWithTiming(ctx, cfg, password, from, recipients, mimeData)
	return result, err
}

// SendRawMessageWithTiming sends one message with a fresh SMTP connection and
// returns timing data for profiling. It preserves the existing connection
// lifetime and delivery classification; the timing is observational only.
func SendRawMessageWithTiming(ctx context.Context, cfg *models.AccountConfig, password, from string, recipients []string, mimeData []byte) (models.SendResult, error, DeliveryTiming) {
	startedAt := time.Now()
	c, err := NewClient(ctx, cfg, password)
	timing := DeliveryTiming{ConnectAuth: time.Since(startedAt)}
	if err != nil {
		timing.Total = time.Since(startedAt)
		return models.SendFailed, err, timing
	}
	defer c.Close()

	timing.ConnectionEstablished = true
	timing.MessagesPerConnection = 1
	result, err, sendTiming := c.sendRawWithTiming(ctx, from, recipients, mimeData)
	timing.Data = sendTiming.Data
	timing.Total = time.Since(startedAt)
	return result, err, timing
}

// authenticatePassword prefers AUTH PLAIN and uses AUTH LOGIN only when the
// server lists LOGIN but not PLAIN, and only over TLS. Capabilities come from
// the post-STARTTLS EHLO. A server that lists neither still gets AUTH PLAIN,
// as before: some leave AUTH out of EHLO or use the old "AUTH=" form.
func authenticatePassword(c *smtp.Client, username, password, tlsMode string) error {
	if !c.SupportsAuth("PLAIN") && tlsMode != mailtransport.TLSModePlaintext && c.SupportsAuth("LOGIN") {
		return c.Auth(sasl.NewLoginClient(username, password))
	}
	return c.Auth(sasl.NewPlainClient("", username, password))
}
