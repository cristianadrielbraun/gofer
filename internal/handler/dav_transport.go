package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// davHTTPTransport carries every CalDAV and CardDAV request. People enter
// those servers themselves, so connections go through netguard and reach a
// private address only when the mail security exceptions approve it. Tests
// replace the transport to reach their local servers.
var davHTTPTransport http.RoundTripper = netguard.NewHTTPTransport(davPrivateTargetAllowed)

var davPrivateTargetPolicy atomic.Pointer[netguard.PrivatePolicy]

// setDAVPrivateTargetPolicy points DAV connections at the instance's mail
// security exceptions. The transport is shared by every request, so the
// policy is set once, when the handler is built.
func setDAVPrivateTargetPolicy(policy netguard.PrivatePolicy) {
	davPrivateTargetPolicy.Store(&policy)
}

func davPrivateTargetAllowed(ctx context.Context, protocol, host string, port int) bool {
	policy := davPrivateTargetPolicy.Load()
	return policy != nil && *policy != nil && (*policy)(ctx, protocol, host, port)
}

// calDAVHTTPTransport and cardDAVHTTPTransport carry every CalDAV and
// CardDAV request. Requests go out over HTTPS, or over plain HTTP only to a
// host and port an administrator approved with an HTTP plaintext exception,
// as JMAP servers do. The check runs on each request, so it covers redirects
// as well.
var (
	calDAVHTTPTransport  http.RoundTripper = davPlaintextGuard{service: "CalDAV"}
	cardDAVHTTPTransport http.RoundTripper = davPlaintextGuard{service: "CardDAV"}
)

var davPlaintextPolicy atomic.Pointer[func(context.Context, string, int) bool]

// setDAVPlaintextPolicy points the DAV plain HTTP check at the instance's
// mail security exceptions, once, when the handler is built.
func setDAVPlaintextPolicy(allowed func(ctx context.Context, host string, port int) bool) {
	davPlaintextPolicy.Store(&allowed)
}

func davPlaintextAllowed(ctx context.Context, host string, port int) bool {
	policy := davPlaintextPolicy.Load()
	return policy != nil && *policy != nil && (*policy)(ctx, host, port)
}

// calDAVURLScheme reports whether a CalDAV URL may use scheme at all; whether
// a plain HTTP server is approved is checked when connecting.
func calDAVURLScheme(scheme string) bool {
	return strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "http")
}

var davServerPolicy atomic.Pointer[func(context.Context, string) error]

// setDAVServerPolicy points DAV connections at the allowed mail servers,
// once, when the handler is built.
func setDAVServerPolicy(check func(ctx context.Context, host string) error) {
	davServerPolicy.Store(&check)
}

func davServerCheck(ctx context.Context, host string) error {
	policy := davServerPolicy.Load()
	if policy == nil || *policy == nil {
		return nil
	}
	return (*policy)(ctx, host)
}

// davRequireProxyChoice makes DAV requests that neither carry bound
// credentials nor a proxy choice on their context fail, so tests find the
// account work that forgot its account's proxy. Without it such a request
// connects directly.
var davRequireProxyChoice atomic.Bool

// RequireDAVProxyChoiceForTests turns on davRequireProxyChoice. Production
// code never calls it.
func RequireDAVProxyChoiceForTests() { davRequireProxyChoice.Store(true) }

// savedPasswordHostsKey marks a context whose DAV requests sign in with a
// saved password, which only goes to the hosts it carries.
type savedPasswordHostsKey struct{}

// withSavedPasswordHosts limits the DAV requests made with ctx to hosts, the
// servers an account already uses: they sign in with a saved password that
// the person didn't type, so it mustn't go anywhere else. The limit holds
// for every request, including redirects and servers that discovery finds.
func withSavedPasswordHosts(ctx context.Context, hosts []string) context.Context {
	return context.WithValue(ctx, savedPasswordHostsKey{}, slices.Clone(hosts))
}

// checkSavedPasswordHost refuses a request made with a saved password to a
// host the context doesn't list. A listed name starting with a dot stands
// for every host under that domain.
func checkSavedPasswordHost(ctx context.Context, host string) error {
	hosts, ok := ctx.Value(savedPasswordHostsKey{}).([]string)
	if !ok || slices.ContainsFunc(hosts, func(allowed string) bool {
		if domain, isDomain := strings.CutPrefix(allowed, "."); isDomain {
			host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
			return strings.HasSuffix(host, "."+strings.ToLower(domain))
		}
		return config.SameServerHost(allowed, host)
	}) {
		return nil
	}
	return config.ErrPasswordForNewServer
}

// checkSavedPasswordURL is checkSavedPasswordHost for a server address. One
// whose host can't be read is refused where the context lists hosts.
func checkSavedPasswordURL(ctx context.Context, address string) error {
	return checkSavedPasswordHost(ctx, config.ServerURLHost(address))
}

// withICloudDAVServers adds iCloud's CardDAV and CalDAV servers to hosts for
// an account whose mail is on iCloud: Gofer names them itself, and the
// app-specific password is for all of them.
func withICloudDAVServers(hosts []string, imapHost string) []string {
	if providers.IsICloudMailHost(imapHost) {
		hosts = append(hosts, "."+providers.ICloudDAVDomain)
	}
	return hosts
}

// accountServerHosts are the servers an account already uses: its mail
// servers and the CardDAV and CalDAV servers it syncs with. Address books and
// calendars that come over JMAP have IDs, which name no server.
func accountServerHosts(data models.EditAccountData) []string {
	hosts := []string{
		data.IMAPHost, data.SMTPHost, config.ServerURLHost(data.JMAPSessionURL),
		config.ServerURLHost(data.CalendarSync.CalDAVBaseURL),
	}
	if data.ContactSync.Provider != providers.ProviderJMAP {
		hosts = append(hosts, config.ServerURLHost(data.ContactSync.BaseURL), config.ServerURLHost(data.ContactSync.AddressBookURL))
		for _, book := range data.ContactSync.AddressBooks {
			hosts = append(hosts, config.ServerURLHost(book.URL))
		}
	}
	if data.CalendarSync.Protocol != storage.CalendarSourceProviderJMAP {
		for _, source := range data.CalendarSync.Sources {
			if strings.Contains(source.RemoteID, "://") {
				hosts = append(hosts, config.ServerURLHost(source.RemoteID))
			}
		}
	}
	hosts = withICloudDAVServers(hosts, data.IMAPHost)
	return slices.DeleteFunc(hosts, func(host string) bool { return strings.TrimSpace(host) == "" })
}

// savedPasswordContext limits the DAV requests made with ctx to the servers
// owner's account id already uses, for work that signs in with a saved
// password the person left blank.
func (h *Handler) savedPasswordContext(ctx context.Context, owner, id string) (context.Context, error) {
	hosts, err := h.accountServerHostsFor(ctx, owner, id)
	if err != nil {
		return ctx, err
	}
	return withSavedPasswordHosts(ctx, hosts), nil
}

// accountServerHostsFor is accountServerHosts for owner's account id.
func (h *Handler) accountServerHostsFor(ctx context.Context, owner, id string) ([]string, error) {
	data, err := h.accountEditData(ctx, owner, id)
	if err != nil {
		return nil, fmt.Errorf("read the account's servers: %w", err)
	}
	return accountServerHosts(*data), nil
}

// davPlaintextGuard refuses plain HTTP to a DAV server nobody approved, any
// request to a server the allowed mail servers leave out, and a saved
// password sent to a server the account doesn't use.
type davPlaintextGuard struct{ service string }

func (g davPlaintextGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	// Work for a known account, such as signing in with a login typed into
	// its settings or into a new account, says so on its context. Other
	// requests take the proxy of the account their login belongs to; a login
	// someone types may be another account's too, so it doesn't override.
	if !netguard.ProxyChosen(req.Context()) {
		if proxy, ok := netguard.CredentialProxy(req); ok {
			req = req.WithContext(netguard.WithProxy(req.Context(), proxy))
		}
	}
	if davRequireProxyChoice.Load() && !netguard.ProxyChosen(req.Context()) {
		return nil, fmt.Errorf("%s request to %s was not given its account's proxy", g.service, req.URL.Host)
	}
	if err := davServerCheck(req.Context(), req.URL.Hostname()); err != nil {
		return nil, err
	}
	if err := checkSavedPasswordHost(req.Context(), req.URL.Hostname()); err != nil {
		return nil, err
	}
	switch strings.ToLower(req.URL.Scheme) {
	case "https":
	case "http":
		host := req.URL.Hostname()
		port, _ := strconv.Atoi(davURLPort(req.URL))
		if !davPlaintextAllowed(req.Context(), host, port) {
			return nil, fmt.Errorf("Gofer won't connect to %s server %s without encryption; an administrator can add an HTTP plaintext exception for %s:%d under Mail security", g.service, req.URL.Host, host, port)
		}
	default:
		return nil, fmt.Errorf("%s does not support %q URLs", g.service, req.URL.Scheme)
	}
	return davDigestRoundTrip(davHTTPTransport, req)
}

// jmapServerAddress is a JMAP account's server address, its scheme, host and
// port, from the session URL. DAV discovery tries it when no address was
// entered: many JMAP servers serve CardDAV and CalDAV on the same address.
func jmapServerAddress(sessionURL string) string {
	u, err := url.Parse(strings.TrimSpace(sessionURL))
	if err != nil || u.Host == "" || (!strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http")) {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// validPushEndpoint accepts the HTTPS address of a browser's push service.
// The browser supplies it, so it is delivered to only through netguard as
// well; this refuses anything that isn't a plain HTTPS URL to begin with.
func validPushEndpoint(endpoint string) bool {
	if len(endpoint) > 2048 {
		return false
	}
	u, err := url.Parse(endpoint)
	return err == nil && strings.EqualFold(u.Scheme, "https") && u.Host != "" && u.User == nil
}
