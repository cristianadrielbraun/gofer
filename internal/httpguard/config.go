package httpguard

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"golang.org/x/net/publicsuffix"
)

const (
	DefaultListenAddr = "127.0.0.1:8090"
	DefaultBaseURL    = "http://local.localhost:8090"

	automationHeader = "X-Gofer-Request"
)

type requestOrigin struct {
	scheme string
	host   string
	port   string
}

type Config struct {
	ListenAddr                 string
	BaseURL                    string
	AllowUnauthenticatedRemote bool
	// AllowInsecureLAN permits a plain-HTTP base URL on a private network address while
	// authentication is enabled. Sign-in cookies then travel unencrypted on that network.
	AllowInsecureLAN bool
	// OutlookWebhooks asks Microsoft Graph to announce Outlook changes at
	// OutlookWebhookPath instead of waiting for the next check.
	OutlookWebhooks bool
	// OutlookWebhooksSkipAllowedCIDRs lets Microsoft's servers reach
	// OutlookWebhookPath even when GOFER_ALLOWED_CIDRS doesn't list them.
	OutlookWebhooksSkipAllowedCIDRs bool
	// outlookWebhookURL is GOFER_OUTLOOK_WEBHOOK_URL, the public address
	// Microsoft posts to when it isn't GOFER_BASE_URL, or empty.
	outlookWebhookURL    string
	outlookWebhookOrigin requestOrigin
	allowedCIDRs         []netip.Prefix
	trustedProxyCIDRs    []netip.Prefix

	baseOrigin     requestOrigin
	listenLoopback bool
	baseLoopback   bool
	// httpsOnly is set when browsers are told to use only HTTPS for
	// GOFER_BASE_URL's host name (ownsHostName).
	httpsOnly      bool
	trustedOrigins map[requestOrigin]struct{}
}

func LoadConfig() (*Config, error) {
	listenAddr := strings.TrimSpace(os.Getenv("GOFER_ADDR"))
	baseURL := strings.TrimSpace(os.Getenv("GOFER_BASE_URL"))

	allowRemote, err := parseOptionalBool("GOFER_ALLOW_UNAUTHENTICATED_REMOTE")
	if err != nil {
		return nil, err
	}

	allowInsecureLAN, err := parseOptionalBool("GOFER_ALLOW_INSECURE_LAN")
	if err != nil {
		return nil, err
	}

	cfg, err := newConfig(listenAddr, baseURL, allowRemote)
	if err != nil {
		return nil, err
	}
	cfg.AllowInsecureLAN = allowInsecureLAN
	cfg.OutlookWebhooks, err = parseOptionalBool("GOFER_OUTLOOK_WEBHOOKS")
	if err != nil {
		return nil, err
	}
	cfg.OutlookWebhooksSkipAllowedCIDRs, err = parseOptionalBool("GOFER_OUTLOOK_WEBHOOKS_SKIP_ALLOWED_CIDRS")
	if err != nil {
		return nil, err
	}
	if err := cfg.setOutlookWebhookURL(os.Getenv("GOFER_OUTLOOK_WEBHOOK_URL")); err != nil {
		return nil, err
	}
	cfg.allowedCIDRs, err = parseCIDRs("GOFER_ALLOWED_CIDRS", os.Getenv("GOFER_ALLOWED_CIDRS"))
	if err != nil {
		return nil, err
	}
	cfg.trustedProxyCIDRs, err = parseCIDRs("GOFER_TRUSTED_PROXY_CIDRS", os.Getenv("GOFER_TRUSTED_PROXY_CIDRS"))
	if err != nil {
		return nil, err
	}
	// A scoped allowlist takes precedence over the old unrestricted override.
	if len(cfg.allowedCIDRs) > 0 {
		cfg.AllowUnauthenticatedRemote = false
	}
	return cfg, nil
}

func newConfig(listenAddr, baseURL string, allowUnauthenticatedRemote bool) (*Config, error) {
	if listenAddr == "" {
		listenAddr = DefaultListenAddr
	}
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}

	listenHost, err := validateListenAddr(listenAddr)
	if err != nil {
		return nil, err
	}

	canonicalBaseURL, baseOrigin, err := validateBaseURL(baseURL)
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		ListenAddr:                 listenAddr,
		BaseURL:                    canonicalBaseURL,
		AllowUnauthenticatedRemote: allowUnauthenticatedRemote,
		baseOrigin:                 baseOrigin,
		listenLoopback:             isLoopbackHost(listenHost),
		baseLoopback:               isLoopbackHost(baseOrigin.host),
		httpsOnly:                  ownsHostName(baseOrigin),
		trustedOrigins:             map[requestOrigin]struct{}{baseOrigin: {}},
	}
	// Loopback names stay trusted when the base URL is a LAN address, so the
	// machine running Gofer can keep using localhost. A remote page cannot make
	// a browser send a loopback Host header to this server.
	for _, host := range []string{"localhost", "local.localhost", "127.0.0.1", "::1"} {
		cfg.trustedOrigins[requestOrigin{scheme: baseOrigin.scheme, host: host, port: baseOrigin.port}] = struct{}{}
	}

	return cfg, nil
}

func (c *Config) ValidateExposure(authEnabled bool) error {
	if !authEnabled && c.hasRemoteExposure() && !c.AllowUnauthenticatedRemote && len(c.allowedCIDRs) == 0 {
		return fmt.Errorf(
			"refusing unauthenticated remote exposure: GOFER_ADDR=%q and GOFER_BASE_URL=%q are only allowed when authentication is enabled or GOFER_ALLOWED_CIDRS explicitly allows client networks",
			c.ListenAddr,
			c.BaseURL,
		)
	}
	if authEnabled && !c.baseLoopback && c.baseOrigin.scheme != "https" && !c.insecureLANBase() {
		return fmt.Errorf("GOFER_BASE_URL must use https for authenticated non-loopback access, or a private network address with GOFER_ALLOW_INSECURE_LAN=true")
	}
	return c.validateOutlookWebhooks(authEnabled)
}

// WarnInsecureLAN reports whether authenticated access is served over plain HTTP on a
// private network address.
func (c *Config) WarnInsecureLAN(authEnabled bool) bool {
	return authEnabled && !c.baseLoopback && c.baseOrigin.scheme != "https" && c.insecureLANBase()
}

func (c *Config) insecureLANBase() bool {
	if !c.AllowInsecureLAN {
		return false
	}
	ip, err := netip.ParseAddr(normalizeHost(c.baseOrigin.host))
	return err == nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

func (c *Config) WarnUnauthenticatedRemote(authEnabled bool) bool {
	return !authEnabled && c.hasRemoteExposure() && c.AllowUnauthenticatedRemote
}

func (c *Config) SecureCookies() bool {
	return c.baseOrigin.scheme == "https"
}

// ownsHostName reports whether origin's host name can be expected to serve
// nothing else over plain HTTP: https on the standard port, on a domain of
// one's own. An address on another port shares its name with something else,
// and a name from a local network, from Tailscale or from a dynamic DNS
// service often stands for a whole machine with other services on it.
func ownsHostName(origin requestOrigin) bool {
	if origin.scheme != "https" || origin.port != "443" {
		return false
	}
	if _, err := netip.ParseAddr(origin.host); err == nil {
		return false
	}
	// The list names the endings anyone can register a domain under. Those
	// of a company that hands out names, such as ts.net, are marked as not
	// managed, and so are endings that don't exist, such as .local.
	suffix, managed := publicsuffix.PublicSuffix(origin.host)
	return managed && suffix != "home.arpa"
}

// wantsHTTPSOnly reports whether a response for rawHost tells the browser
// to use only HTTPS from then on. Gofer's other addresses, such as
// localhost or the Outlook webhook's, are left as they are.
func (c *Config) wantsHTTPSOnly(rawHost string) bool {
	if !c.httpsOnly {
		return false
	}
	origin, err := originFromHost(rawHost, c.baseOrigin.scheme)
	return err == nil && origin == c.baseOrigin
}

func (c *Config) hasRemoteExposure() bool {
	return !c.listenLoopback || !c.baseLoopback
}

func (c *Config) trustsHost(rawHost string) bool {
	origin, err := originFromHost(rawHost, c.baseOrigin.scheme)
	if err != nil {
		return false
	}
	_, ok := c.trustedOrigins[origin]
	return ok
}

func (c *Config) trustsOrigin(rawOrigin string) bool {
	origin, err := originFromURL(rawOrigin, false)
	if err != nil {
		return false
	}
	_, ok := c.trustedOrigins[origin]
	return ok
}

func (c *Config) trustsReferer(rawReferer string) bool {
	origin, err := originFromURL(rawReferer, true)
	if err != nil {
		return false
	}
	_, ok := c.trustedOrigins[origin]
	return ok
}

func parseOptionalBool(name string) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return false, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", name)
	}
	return value, nil
}

func validateListenAddr(raw string) (string, error) {
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		return "", fmt.Errorf("invalid GOFER_ADDR %q: expected host:port", raw)
	}
	if err := validatePort(port); err != nil {
		return "", fmt.Errorf("invalid GOFER_ADDR %q: %w", raw, err)
	}
	return normalizeHost(host), nil
}

func validateBaseURL(raw string) (string, requestOrigin, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", requestOrigin{}, fmt.Errorf("invalid GOFER_BASE_URL %q: %w", raw, err)
	}
	parsed.Scheme = strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", requestOrigin{}, fmt.Errorf("invalid GOFER_BASE_URL %q: scheme must be http or https", raw)
	}
	if parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil || parsed.Opaque != "" {
		return "", requestOrigin{}, fmt.Errorf("invalid GOFER_BASE_URL %q: an absolute URL without credentials is required", raw)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", requestOrigin{}, fmt.Errorf("invalid GOFER_BASE_URL %q: paths are not allowed", raw)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		return "", requestOrigin{}, fmt.Errorf("invalid GOFER_BASE_URL %q: query strings and fragments are not allowed", raw)
	}

	host := normalizeHost(parsed.Hostname())
	port := parsed.Port()
	if port != "" {
		if err := validatePort(port); err != nil {
			return "", requestOrigin{}, fmt.Errorf("invalid GOFER_BASE_URL %q: %w", raw, err)
		}
	}

	parsed.Host = formatHostPort(host, port)
	parsed.Path = ""
	parsed.RawPath = ""
	origin := requestOrigin{
		scheme: parsed.Scheme,
		host:   host,
		port:   effectivePort(parsed.Scheme, port),
	}
	return parsed.String(), origin, nil
}

func originFromHost(rawHost, scheme string) (requestOrigin, error) {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" || strings.ContainsAny(rawHost, `/\`) {
		return requestOrigin{}, fmt.Errorf("invalid host")
	}

	var host, port string
	if strings.HasPrefix(rawHost, "[") && strings.HasSuffix(rawHost, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(rawHost, "["), "]")
	} else if strings.Contains(rawHost, ":") {
		var err error
		host, port, err = net.SplitHostPort(rawHost)
		if err != nil {
			return requestOrigin{}, err
		}
	} else {
		host = rawHost
	}
	host = normalizeHost(host)
	if host == "" {
		return requestOrigin{}, fmt.Errorf("invalid host")
	}
	if port != "" {
		if err := validatePort(port); err != nil {
			return requestOrigin{}, err
		}
	}
	return requestOrigin{scheme: scheme, host: host, port: effectivePort(scheme, port)}, nil
}

func originFromURL(raw string, allowPath bool) (requestOrigin, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || strings.ContainsAny(raw, "\r\n\t ") {
		return requestOrigin{}, fmt.Errorf("invalid origin")
	}

	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil || parsed.Opaque != "" {
		return requestOrigin{}, fmt.Errorf("invalid origin")
	}
	if !allowPath && parsed.Path != "" {
		return requestOrigin{}, fmt.Errorf("origin must not contain a path")
	}
	if !allowPath && (parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery) {
		return requestOrigin{}, fmt.Errorf("origin must not contain a query or fragment")
	}

	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return requestOrigin{}, fmt.Errorf("invalid origin scheme")
	}
	port := parsed.Port()
	if port != "" {
		if err := validatePort(port); err != nil {
			return requestOrigin{}, err
		}
	}
	return requestOrigin{
		scheme: scheme,
		host:   normalizeHost(parsed.Hostname()),
		port:   effectivePort(scheme, port),
	}, nil
}

func validatePort(raw string) error {
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("port must be a number between 1 and 65535")
	}
	return nil
}

func normalizeHost(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	raw = strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]")
	return strings.TrimSuffix(raw, ".")
}

func formatHostPort(host, port string) string {
	if port != "" {
		return net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

func effectivePort(scheme, port string) string {
	if port != "" {
		return port
	}
	if scheme == "https" {
		return "443"
	}
	return "80"
}

func isLoopbackHost(host string) bool {
	host = normalizeHost(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
