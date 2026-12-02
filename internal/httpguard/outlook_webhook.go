package httpguard

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
)

// OutlookWebhookPath receives Outlook change notifications from Microsoft
// Graph when GOFER_OUTLOOK_WEBHOOKS is enabled. Microsoft's servers send no
// session or origin, so the endpoint skips those checks and accepts only
// notifications that carry a subscription's own secret. GOFER_ALLOWED_CIDRS
// still applies unless GOFER_OUTLOOK_WEBHOOKS_SKIP_ALLOWED_CIDRS is set.
const OutlookWebhookPath = "/webhooks/outlook"

// OutlookWebhookURL is where Graph sends notifications: GOFER_OUTLOOK_WEBHOOK_URL
// when it is set, otherwise OutlookWebhookPath under GOFER_BASE_URL. It is
// empty when GOFER_OUTLOOK_WEBHOOKS is off.
func (c *Config) OutlookWebhookURL() string {
	if !c.OutlookWebhooks {
		return ""
	}
	if c.outlookWebhookURL != "" {
		return c.outlookWebhookURL
	}
	return c.BaseURL + OutlookWebhookPath
}

func (c *Config) isOutlookWebhook(path string) bool {
	return c.OutlookWebhooks && path == OutlookWebhookPath
}

// setOutlookWebhookURL takes GOFER_OUTLOOK_WEBHOOK_URL, which lets Microsoft
// reach the webhook at a public address while GOFER_BASE_URL stays on a
// private one. Without a path it gets OutlookWebhookPath. Any other path is
// the reverse proxy's to send on to OutlookWebhookPath.
func (c *Config) setOutlookWebhookURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid GOFER_OUTLOOK_WEBHOOK_URL %q: %w", raw, err)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if parsed.Scheme != "https" {
		return fmt.Errorf("invalid GOFER_OUTLOOK_WEBHOOK_URL %q: Microsoft only sends to https addresses", raw)
	}
	if parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil || parsed.Opaque != "" {
		return fmt.Errorf("invalid GOFER_OUTLOOK_WEBHOOK_URL %q: an absolute URL without credentials is required", raw)
	}
	// Microsoft adds its own query string when it checks the address.
	if parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		return fmt.Errorf("invalid GOFER_OUTLOOK_WEBHOOK_URL %q: query strings and fragments are not allowed", raw)
	}
	host := normalizeHost(parsed.Hostname())
	port := parsed.Port()
	if port != "" {
		if err := validatePort(port); err != nil {
			return fmt.Errorf("invalid GOFER_OUTLOOK_WEBHOOK_URL %q: %w", raw, err)
		}
	}
	parsed.Host = formatHostPort(host, port)
	if parsed.Path == "" || parsed.Path == "/" {
		parsed.Path, parsed.RawPath = OutlookWebhookPath, ""
	}
	c.outlookWebhookURL = parsed.String()
	c.outlookWebhookOrigin = requestOrigin{scheme: parsed.Scheme, host: host, port: effectivePort(parsed.Scheme, port)}
	return nil
}

// trustsOutlookWebhookHost reports whether a request for the webhook came in
// under GOFER_OUTLOOK_WEBHOOK_URL's host. That host is only trusted for the
// webhook, so it can't be used to load the rest of Gofer.
func (c *Config) trustsOutlookWebhookHost(rawHost string) bool {
	if c.outlookWebhookURL == "" {
		return false
	}
	origin, err := originFromHost(rawHost, c.outlookWebhookOrigin.scheme)
	return err == nil && origin == c.outlookWebhookOrigin
}

// WarnOutlookWebhooksBehindAllowlist reports whether GOFER_ALLOWED_CIDRS may
// turn away Microsoft's servers, because skipping it wasn't confirmed.
func (c *Config) WarnOutlookWebhooksBehindAllowlist() bool {
	return c.OutlookWebhooks && len(c.allowedCIDRs) > 0 && !c.OutlookWebhooksSkipAllowedCIDRs
}

// validateOutlookWebhooks checks that Microsoft could reach the endpoint at
// all: Graph only sends to public HTTPS addresses.
func (c *Config) validateOutlookWebhooks(authEnabled bool) error {
	if !c.OutlookWebhooks {
		if c.OutlookWebhooksSkipAllowedCIDRs {
			return errors.New("GOFER_OUTLOOK_WEBHOOKS_SKIP_ALLOWED_CIDRS requires GOFER_OUTLOOK_WEBHOOKS=true")
		}
		if c.outlookWebhookURL != "" {
			return errors.New("GOFER_OUTLOOK_WEBHOOK_URL requires GOFER_OUTLOOK_WEBHOOKS=true")
		}
		return nil
	}
	if !authEnabled {
		return errors.New("GOFER_OUTLOOK_WEBHOOKS requires personal or managed authentication")
	}
	if c.outlookWebhookURL != "" {
		if !isPublicHTTPS(c.outlookWebhookOrigin) {
			return errors.New("GOFER_OUTLOOK_WEBHOOK_URL must be a public https address")
		}
		return nil
	}
	if !isPublicHTTPS(c.baseOrigin) {
		return errors.New("GOFER_OUTLOOK_WEBHOOKS requires GOFER_BASE_URL, or GOFER_OUTLOOK_WEBHOOK_URL, to be a public https address")
	}
	return nil
}

// isPublicHTTPS reports whether Microsoft could send to origin: https on a
// host name or a public address, never loopback or a private network.
func isPublicHTTPS(origin requestOrigin) bool {
	if origin.scheme != "https" || isLoopbackHost(origin.host) {
		return false
	}
	if ip, err := netip.ParseAddr(normalizeHost(origin.host)); err == nil {
		return ip.IsGlobalUnicast() && !ip.IsPrivate()
	}
	return true
}
