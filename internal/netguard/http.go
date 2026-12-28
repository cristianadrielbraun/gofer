package netguard

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/idna"
)

// PrivatePolicy approves one private target, such as a calendar server on the
// local network, for protocol ("http" or "https"), host and port.
type PrivatePolicy func(ctx context.Context, protocol, host string, port int) bool

// NewHTTPTransport returns an HTTP transport whose every connection goes
// through Dial: private addresses only when allowPrivate approves them, no
// proxy from the environment, and each redirect checked again as its own
// request. A nil policy approves no private target.
//
// allowPrivate is asked for every request, not only when one connects: people
// with different exceptions share the transport. Requests it approves and
// requests it doesn't have separate pools of connections, so nobody is handed
// a connection to a private server that was opened for someone else.
//
// A request whose context carries a proxy (WithProxy) goes through it. Each
// proxy gets its own pools too, so a connection opened through one proxy, or
// directly, is never reused for another.
func NewHTTPTransport(allowPrivate PrivatePolicy) http.RoundTripper {
	return &guardedTransport{allowPrivate: allowPrivate, pools: map[guardedPool]*http.Transport{}}
}

// guardedPool is what requests must have in common to share connections.
type guardedPool struct {
	proxy string // Proxy.key
	// private is set for requests to servers approved on a private address.
	private bool
}

type guardedTransport struct {
	allowPrivate PrivatePolicy
	mu           sync.Mutex
	pools        map[guardedPool]*http.Transport
}

func (t *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if override := testTransport.Load(); override != nil && *override != nil {
		return (*override).RoundTrip(req)
	}
	private := t.privateAllowed(req.Context(), req.URL)
	return t.transportFor(ProxyFrom(req.Context()), private).RoundTrip(req)
}

// privateAllowed reports whether the policy approves the server of target on
// a private address. It asks for the host and port http.Transport connects
// to, with an international name in its ASCII form.
func (t *guardedTransport) privateAllowed(ctx context.Context, target *url.URL) bool {
	if t.allowPrivate == nil || target == nil {
		return false
	}
	host, portText := target.Hostname(), target.Port()
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	if portText == "" {
		portText = map[string]string{"http": "80", "https": "443"}[target.Scheme]
	}
	port, err := strconv.Atoi(portText)
	return err == nil && t.allowPrivate(ctx, target.Scheme, host, port)
}

// transportFor returns the pool for proxy and for requests that may or may
// not reach a private address, creating it on first use. Pools of proxies
// nobody uses any more only hold idle connections, which close by themselves
// after IdleConnTimeout.
func (t *guardedTransport) transportFor(proxy *Proxy, private bool) *http.Transport {
	key := guardedPool{proxy: proxy.key(), private: private}
	t.mu.Lock()
	defer t.mu.Unlock()
	inner := t.pools[key]
	if inner == nil {
		if proxy != nil {
			pinned := *proxy // the caller may change its copy later
			proxy = &pinned
		}
		inner = newGuardedHTTPTransport(private, proxy)
		t.pools[key] = inner
	}
	return inner
}

// CloseIdleConnections closes idle connections of every pool.
func (t *guardedTransport) CloseIdleConnections() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, inner := range t.pools {
		inner.CloseIdleConnections()
	}
}

var testTransport atomic.Pointer[http.RoundTripper]

// UseTransportForTests sends every guarded transport's requests through rt,
// or through the guarded transports themselves when rt is nil, until the
// returned function restores the previous one. It is for tests in
// other packages that serve outbound requests from local servers; production
// code never calls it.
func UseTransportForTests(rt http.RoundTripper) (restore func()) {
	previous := testTransport.Swap(&rt)
	return func() { testTransport.Store(previous) }
}

// newGuardedHTTPTransport connects through proxy, or directly when it is nil,
// whatever proxy the dial context carries, and to private addresses only when
// allowPrivate is set: the pool it belongs to decides both.
func newGuardedHTTPTransport(allowPrivate bool, proxy *Proxy) *http.Transport {
	dialer := &Dialer{Dialer: &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}}
	dial := func(ctx context.Context, protocol, address string) (net.Conn, error) {
		ctx = WithProxy(ctx, proxy)
		host, portText, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			return nil, err
		}
		return dialer.Dial(ctx, protocol, host, port, allowPrivate)
	}
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			return dial(ctx, "http", address)
		},
		DialTLSContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			conn, err := dial(ctx, "https", address)
			if err != nil {
				return nil, err
			}
			host, _, _ := net.SplitHostPort(address)
			tlsConn := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				_ = conn.Close()
				return nil, err
			}
			return tlsConn, nil
		},
		MaxIdleConns:           32,
		IdleConnTimeout:        90 * time.Second,
		ResponseHeaderTimeout:  30 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

// ProxyTransport sends every request through proxy, whatever proxy its
// context carries; a nil proxy means direct connections. next must connect
// with Dial, as transports from NewHTTPTransport do.
func ProxyTransport(next http.RoundTripper, proxy *Proxy) http.RoundTripper {
	return proxyTransport{next: next, proxy: proxy}
}

type proxyTransport struct {
	next  http.RoundTripper
	proxy *Proxy
}

func (t proxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.next.RoundTrip(req.WithContext(WithProxy(req.Context(), t.proxy)))
}

// CloseIdleConnections closes the idle connections of next.
func (t proxyTransport) CloseIdleConnections() {
	if closer, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// ProxySourceTransport sends every request through the proxy pick returns for
// it, or directly when pick returns nil. It is for requests made for nobody's
// account in particular, which take the default proxy. A pick that fails
// fails the request rather than connecting directly. next must connect with
// Dial, as transports from NewHTTPTransport do.
func ProxySourceTransport(next http.RoundTripper, pick func(context.Context) (*Proxy, error)) http.RoundTripper {
	return proxySourceTransport{next: next, pick: pick}
}

type proxySourceTransport struct {
	next http.RoundTripper
	pick func(context.Context) (*Proxy, error)
}

func (t proxySourceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := t.pick(req.Context())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, &ProxyError{Proxy: "default", Err: err}
	}
	return t.next.RoundTrip(req.WithContext(WithProxy(req.Context(), proxy)))
}

// CloseIdleConnections closes the idle connections of next.
func (t proxySourceTransport) CloseIdleConnections() {
	if closer, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
