package httpguard

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"unicode/utf16"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// strictTransportSecurity has browsers use only HTTPS for Gofer's host name,
// even when a link or a typed address says http, until a year after the last
// visit. It leaves subdomains alone, because they may not be Gofer's.
const strictTransportSecurity = "max-age=31536000"

func (c *Config) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		if c.wantsHTTPSOnly(r.Host) {
			w.Header().Set("Strict-Transport-Security", strictTransportSecurity)
		}
		r = c.withClientAddress(r)

		if !c.trustsHost(r.Host) && !(c.isOutlookWebhook(r.URL.Path) && c.trustsOutlookWebhookHost(r.Host)) {
			requestBlocked(w, r, "httpguard.untrusted_host", http.StatusMisdirectedRequest)
			return
		}
		// Browsers send policy reports on their own, without the headers the
		// same-origin check expects. Reports are only logged.
		if r.URL.Path == ScriptPolicyReportPath {
			handleScriptPolicyReport(w, r)
			return
		}
		if c.isOutlookWebhook(r.URL.Path) || isTokenAuthenticated(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if isAdminAPI(r.URL.Path) {
			// A browser marks what another site makes it send; scripts send
			// no such mark. Refused here, those requests can't use up the
			// API's allowance for wrong tokens from someone's address.
			if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
				requestBlocked(w, r, "httpguard.cross_origin", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if requiresSameOrigin(r) && !c.isSameOriginRequest(r) {
			requestBlocked(w, r, "httpguard.cross_origin", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// HTMX does not display error response bodies. Send a separate notification
// while keeping the rejection status and leaving the current form intact.
// requestBlocked refuses r with the message under key. The guard runs before
// the signed-in language is known, so the message follows the language
// cookie or the browser; the log keeps the English.
func requestBlocked(w http.ResponseWriter, r *http.Request, key string, status int) {
	log.Printf("HTTP guard: %s %s: %s", r.Method, r.URL.Path, i18n.Translate(i18n.English, key))
	message := i18n.Translate(i18n.FromRequest(r), key)
	if r.Header.Get("HX-Request") == "true" {
		trigger, _ := json.Marshal(map[string]string{"gofer-request-blocked": message})
		w.Header().Set("HX-Trigger", asciiJSON(trigger))
	}
	http.Error(w, message, status)
}

// AdminAPIPrefix is where the admin API answers (auth.AdminAPIPath). Its
// requests sign in with a bearer token and never with the browser's
// cookies, so another site can't make someone's browser act through it,
// and scripts send no Origin: the same-origin check would only get in the
// way. Requests a browser marks as another site's are still refused.
const AdminAPIPrefix = "/api/admin/v1/"

func isAdminAPI(path string) bool {
	return strings.HasPrefix(path, AdminAPIPrefix)
}

func requiresSameOrigin(r *http.Request) bool {
	if r.URL.Path == "/api/events" || r.URL.Path == "/api/admin/events" || isTranslatedBodyPath(r.URL.Path) {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// isTranslatedBodyPath reports whether path asks for a message translated.
// Opening it sends the message to a translation service, so a link on
// another site must not do it with the reader's session.
func isTranslatedBodyPath(path string) bool {
	id, ok := strings.CutPrefix(path, "/email/")
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, "/body/translated")
	return ok && id != "" && !strings.Contains(id, "/")
}

func (c *Config) isSameOriginRequest(r *http.Request) bool {
	fetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if fetchSite == "cross-site" {
		return false
	}

	if origins := r.Header.Values("Origin"); len(origins) != 0 {
		if len(origins) != 1 {
			return false
		}
		// Some privacy-hardened browsers serialize a legitimate form origin as
		// "null" while still supplying browser-controlled same-origin Fetch
		// Metadata. Treat that narrow combination like an unavailable Origin;
		// every other null-origin request remains untrusted.
		if strings.TrimSpace(origins[0]) == "null" {
			return fetchSite == "same-origin"
		}
		return c.trustsOrigin(origins[0])
	}
	if referers := r.Header.Values("Referer"); len(referers) != 0 {
		return len(referers) == 1 && c.trustsReferer(referers[0])
	}
	if fetchSite == "same-origin" {
		return true
	}
	return r.Header.Get(automationHeader) == "1"
}

func setSecurityHeaders(w http.ResponseWriter) {
	headers := w.Header()
	setPagePolicy(headers)
	headers.Set("Cross-Origin-Resource-Policy", "same-origin")
	headers.Set("Referrer-Policy", "same-origin")
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("X-Frame-Options", "SAMEORIGIN")
}

// asciiJSON escapes the non-ASCII characters of encoded JSON, such as the
// accents of a translated message, since browsers read header bytes as
// Latin-1.
func asciiJSON(encoded []byte) string {
	var b strings.Builder
	for _, r := range string(encoded) {
		if r < 0x80 {
			b.WriteRune(r)
			continue
		}
		if r > 0xFFFF {
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&b, "\\u%04x\\u%04x", high, low)
			continue
		}
		fmt.Fprintf(&b, "\\u%04x", r)
	}
	return b.String()
}
