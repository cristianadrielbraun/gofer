package avatar

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/publicsuffix"

	"github.com/cristianadrielbraun/gofer/internal/netguard"
)

const (
	positiveTTL  = 7 * 24 * time.Hour
	negativeTTL  = 24 * time.Hour
	maxImageSize = 2 << 20
	maxHTMLSize  = 256 << 10
	maxRedirects = 5
)

var gravatarHashPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
var svgEventAttrPattern = regexp.MustCompile(`(?i)[[:space:]]on[a-z]+[[:space:]]*=`)
var errAvatarURLMustUseHTTPS = errors.New("avatar url must use https")

type Image struct {
	Data        []byte
	ContentType string
	ExpiresAt   time.Time
	Source      string
	SourceURL   string
}

type Resolver struct {
	client       *http.Client
	lookupTXT    func(context.Context, string) ([]string, error)
	lookupIPAddr func(context.Context, string) ([]net.IPAddr, error)
	allowPrivate netguard.PrivatePolicy
	mu           sync.Mutex
	cache        map[string]cacheEntry
	inFlight     map[string]*inFlightLookup
}

type cacheEntry struct {
	image   Image
	found   bool
	expires time.Time
}

type inFlightLookup struct {
	done  chan struct{}
	image Image
	found bool
	err   error
}

func NewResolver() *Resolver {
	r := &Resolver{
		lookupTXT:    net.DefaultResolver.LookupTXT,
		lookupIPAddr: net.DefaultResolver.LookupIPAddr,
		cache:        make(map[string]cacheEntry),
		inFlight:     make(map[string]*inFlightLookup),
	}
	// Avatar addresses come from senders' domains, so they reach a private
	// address only when SetPrivatePolicy approves it; netguard also checks
	// every redirect as it connects.
	r.client = &http.Client{Timeout: 4 * time.Second, Transport: netguard.NewHTTPTransport(r.privateTargetAllowed)}
	return r
}

// SetPrivatePolicy lets avatar requests reach the servers on a private
// address that policy approves. Set it before the first lookup. Without it,
// no private address is reached.
func (r *Resolver) SetPrivatePolicy(policy netguard.PrivatePolicy) {
	r.allowPrivate = policy
}

func (r *Resolver) privateTargetAllowed(ctx context.Context, protocol, host string, port int) bool {
	return r.allowPrivate != nil && r.allowPrivate(ctx, protocol, host, port)
}

// SetProxySource sends avatar requests through the proxy pick returns, the
// default proxy: avatars are looked up for whoever's mail shows them, not
// for one account.
func (r *Resolver) SetProxySource(pick func(context.Context) (*netguard.Proxy, error)) {
	r.client.Transport = netguard.ProxySourceTransport(r.client.Transport, pick)
}

func (r *Resolver) ClearCache() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.cache = make(map[string]cacheEntry)
	r.mu.Unlock()
}

// avatarImageTypes are the content types an avatar may be stored and served
// with.
var avatarImageTypes = map[string]bool{
	"image/avif":               true,
	"image/bmp":                true,
	"image/gif":                true,
	"image/jpeg":               true,
	"image/png":                true,
	"image/svg+xml":            true,
	"image/webp":               true,
	"image/x-icon":             true,
	"image/vnd.microsoft.icon": true,
}

// ImageContentType returns the image type a Content-Type header names, or
// false. The header comes from the sender's own server, so anything but one
// plain image type is refused: browsers read "image/png, text/html" as a page.
func ImageContentType(header string) (string, bool) {
	header = strings.TrimSpace(header)
	if header == "" || strings.Contains(header, ",") {
		return "", false
	}
	mediaType, _, err := mime.ParseMediaType(header)
	if err != nil {
		return "", false
	}
	switch mediaType {
	case "image/jpg":
		mediaType = "image/jpeg"
	case "application/svg+xml":
		mediaType = "image/svg+xml"
	}
	if !avatarImageTypes[mediaType] {
		return "", false
	}
	return mediaType, true
}

func GravatarHash(email string) string {
	normalized := strings.ToLower(strings.TrimSpace(email))
	if normalized == "" || !strings.Contains(normalized, "@") {
		return ""
	}
	sum := md5.Sum([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

func EmailDomain(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndex(email, "@")
	if at < 0 || at == len(email)-1 {
		return ""
	}
	domain := strings.Trim(strings.TrimSpace(email[at+1:]), ".")
	if domain == "" || !strings.Contains(domain, ".") {
		return ""
	}
	return domain
}

func IsPublicMailboxDomain(domain string) bool {
	domain = strings.ToLower(strings.Trim(strings.TrimSpace(domain), "."))
	if domain == "" {
		return false
	}
	publicMailDomains := map[string]struct{}{
		"aol.com":        {},
		"duck.com":       {},
		"fastmail.com":   {},
		"gmail.com":      {},
		"gmx.com":        {},
		"googlemail.com": {},
		"hey.com":        {},
		"hotmail.com":    {},
		"icloud.com":     {},
		"live.com":       {},
		"mac.com":        {},
		"mail.com":       {},
		"me.com":         {},
		"msn.com":        {},
		"outlook.com":    {},
		"pm.me":          {},
		"proton.me":      {},
		"protonmail.com": {},
		"yahoo.com":      {},
		"yandex.com":     {},
		"zoho.com":       {},
	}
	_, ok := publicMailDomains[domain]
	return ok
}

func ParseBIMILogoURL(records []string) string {
	for _, record := range records {
		if !strings.Contains(strings.ToUpper(record), "BIMI1") {
			continue
		}
		parts := strings.Split(record, ";")
		valid := false
		logoURL := ""
		for _, part := range parts {
			key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok {
				continue
			}
			key = strings.ToLower(strings.TrimSpace(key))
			value = strings.TrimSpace(value)
			switch key {
			case "v":
				valid = strings.EqualFold(value, "BIMI1")
			case "l":
				logoURL = value
			}
		}
		if valid && logoURL != "" {
			return logoURL
		}
	}
	return ""
}

func IsGravatarHash(hash string) bool {
	return gravatarHashPattern.MatchString(strings.ToLower(strings.TrimSpace(hash)))
}

func (r *Resolver) ResolveGravatar(ctx context.Context, hash string) (Image, bool, error) {
	return r.resolveHashedAvatar(ctx, "gravatar", hash, r.fetchGravatar)
}

func (r *Resolver) ResolveLibravatar(ctx context.Context, hash string) (Image, bool, error) {
	return r.resolveHashedAvatar(ctx, "libravatar", hash, r.fetchLibravatar)
}

func (r *Resolver) resolveHashedAvatar(ctx context.Context, source, hash string, fetch func(context.Context, string) (Image, bool, error)) (Image, bool, error) {
	if r == nil {
		return Image{}, false, fmt.Errorf("avatar resolver is nil")
	}
	hash = strings.ToLower(strings.TrimSpace(hash))
	if !IsGravatarHash(hash) {
		return Image{}, false, nil
	}

	cacheKey := source + ":" + hash
	now := time.Now()
	r.mu.Lock()
	if entry, ok := r.cache[cacheKey]; ok && now.Before(entry.expires) {
		r.mu.Unlock()
		return entry.image, entry.found, nil
	}
	r.mu.Unlock()

	image, found, err := fetch(ctx, hash)
	if err != nil {
		return Image{}, false, err
	}

	expires := now.Add(negativeTTL)
	if found {
		expires = now.Add(positiveTTL)
		image.ExpiresAt = expires
		image.Source = source
	}

	r.mu.Lock()
	r.cache[cacheKey] = cacheEntry{image: image, found: found, expires: expires}
	r.mu.Unlock()

	return image, found, nil
}

func (r *Resolver) ResolveBIMI(ctx context.Context, email string) (Image, bool, error) {
	if r == nil {
		return Image{}, false, fmt.Errorf("avatar resolver is nil")
	}
	domain := EmailDomain(email)
	if domain == "" || IsPublicMailboxDomain(domain) {
		return Image{}, false, nil
	}

	cacheKey := "bimi:" + domain
	now := time.Now()
	r.mu.Lock()
	if entry, ok := r.cache[cacheKey]; ok && now.Before(entry.expires) {
		r.mu.Unlock()
		return entry.image, entry.found, nil
	}
	r.mu.Unlock()

	image, found, err := r.fetchBIMI(ctx, domain)
	if err != nil {
		return Image{}, false, err
	}

	expires := now.Add(negativeTTL)
	if found {
		expires = now.Add(positiveTTL)
		image.ExpiresAt = expires
		image.Source = "bimi"
	}

	r.mu.Lock()
	r.cache[cacheKey] = cacheEntry{image: image, found: found, expires: expires}
	r.mu.Unlock()

	return image, found, nil
}

func (r *Resolver) ResolveDomainIcon(ctx context.Context, email string) (Image, bool, error) {
	if r == nil {
		return Image{}, false, fmt.Errorf("avatar resolver is nil")
	}
	domain := EmailDomain(email)
	if domain == "" || IsPublicMailboxDomain(domain) {
		return Image{}, false, nil
	}

	cacheKey := "domain_icon:" + domain
	now := time.Now()
	r.mu.Lock()
	if entry, ok := r.cache[cacheKey]; ok && now.Before(entry.expires) {
		r.mu.Unlock()
		return entry.image, entry.found, nil
	}
	r.mu.Unlock()

	image, found, err := r.fetchDomainIconDeduped(ctx, cacheKey, domain)
	if err != nil {
		return Image{}, false, err
	}

	expires := now.Add(negativeTTL)
	if found {
		expires = now.Add(positiveTTL)
		image.ExpiresAt = expires
		image.Source = "domain_icon"
	}

	r.mu.Lock()
	r.cache[cacheKey] = cacheEntry{image: image, found: found, expires: expires}
	r.mu.Unlock()

	return image, found, nil
}

func (r *Resolver) fetchDomainIconDeduped(ctx context.Context, cacheKey, domain string) (Image, bool, error) {
	r.mu.Lock()
	if call := r.inFlight[cacheKey]; call != nil {
		done := call.done
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return Image{}, false, ctx.Err()
		case <-done:
			return call.image, call.found, call.err
		}
	}
	call := &inFlightLookup{done: make(chan struct{})}
	r.inFlight[cacheKey] = call
	r.mu.Unlock()

	call.image, call.found, call.err = r.fetchDomainIcon(ctx, domain)
	r.mu.Lock()
	delete(r.inFlight, cacheKey)
	close(call.done)
	r.mu.Unlock()
	return call.image, call.found, call.err
}

func (r *Resolver) fetchGravatar(ctx context.Context, hash string) (Image, bool, error) {
	url := fmt.Sprintf("https://www.gravatar.com/avatar/%s?s=96&d=404&r=pg", hash)
	return r.fetchHashedAvatar(ctx, "gravatar", url)
}

func (r *Resolver) fetchLibravatar(ctx context.Context, hash string) (Image, bool, error) {
	url := fmt.Sprintf("https://seccdn.libravatar.org/avatar/%s?s=96&d=404", hash)
	return r.fetchHashedAvatar(ctx, "libravatar", url)
}

func (r *Resolver) fetchHashedAvatar(ctx context.Context, source, rawURL string) (Image, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Image{}, false, err
	}
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif;q=0.8,*/*;q=0.5")
	req.Header.Set("User-Agent", "GoferMail/1.0")

	resp, err := r.client.Do(req)
	if err != nil {
		return Image{}, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return Image{}, false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Image{}, false, fmt.Errorf("%s returned %d", source, resp.StatusCode)
	}

	contentType, ok := ImageContentType(resp.Header.Get("Content-Type"))
	if !ok {
		return Image{}, false, fmt.Errorf("%s returned non-image content type %q", source, resp.Header.Get("Content-Type"))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageSize+1))
	if err != nil {
		return Image{}, false, err
	}
	if len(data) == 0 {
		return Image{}, false, nil
	}
	if len(data) > maxImageSize {
		return Image{}, false, fmt.Errorf("%s image exceeds %d bytes", source, maxImageSize)
	}

	return Image{Data: data, ContentType: contentType, Source: source, SourceURL: rawURL}, true, nil
}

func (r *Resolver) fetchBIMI(ctx context.Context, domain string) (_ Image, _ bool, err error) {
	defer recoverAvatarPanic("BIMI logo of "+domain, &err)
	records, err := r.lookupTXT(ctx, "default._bimi."+domain)
	if err != nil {
		if dnsErr, ok := err.(*net.DNSError); ok && dnsErr.IsNotFound {
			return Image{}, false, nil
		}
		return Image{}, false, err
	}
	logoURL := ParseBIMILogoURL(records)
	if logoURL == "" {
		return Image{}, false, nil
	}
	return r.fetchBIMILogo(ctx, logoURL)
}

func (r *Resolver) fetchBIMILogo(ctx context.Context, rawURL string) (Image, bool, error) {
	if err := r.validateRemoteAvatarURL(ctx, rawURL); err != nil {
		return Image{}, false, err
	}
	client := *r.client
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return http.ErrUseLastResponse
		}
		return r.validateRemoteAvatarRedirect(req)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Image{}, false, err
	}
	req.Header.Set("Accept", "image/svg+xml")
	req.Header.Set("User-Agent", "GoferMail/1.0")

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errAvatarURLMustUseHTTPS) {
			return Image{}, false, nil
		}
		return Image{}, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return Image{}, false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Image{}, false, fmt.Errorf("bimi logo returned %d", resp.StatusCode)
	}

	contentType := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if contentType != "image/svg+xml" && contentType != "application/svg+xml" {
		return Image{}, false, fmt.Errorf("bimi logo returned unsupported content type %q", contentType)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageSize+1))
	if err != nil {
		return Image{}, false, err
	}
	if len(data) == 0 {
		return Image{}, false, nil
	}
	if len(data) > maxImageSize {
		return Image{}, false, fmt.Errorf("bimi logo exceeds %d bytes", maxImageSize)
	}
	if !isSafeSVG(data) {
		return Image{}, false, fmt.Errorf("bimi logo is not safe SVG")
	}

	return Image{Data: data, ContentType: "image/svg+xml", Source: "bimi", SourceURL: rawURL}, true, nil
}

func (r *Resolver) fetchDomainIcon(ctx context.Context, domain string) (Image, bool, error) {
	image, found, err := r.fetchDomainIconForDomain(ctx, domain)
	if err == nil || found || !isRemoteConnectionError(err) {
		return image, found, err
	}

	root, rootErr := registrableDomain(domain)
	if rootErr != nil || root == "" || root == domain {
		return image, found, err
	}
	return r.fetchDomainIconForDomain(ctx, root)
}

func (r *Resolver) fetchDomainIconForDomain(ctx context.Context, domain string) (Image, bool, error) {
	image, found, directErr := r.fetchFirstDomainIconCandidate(ctx, domainIconFallbackURLs(domain))
	if found {
		return image, true, nil
	}

	candidates, discoverErr := r.discoverDomainIconURLs(ctx, domain)
	image, found, discoveredErr := r.fetchFirstDomainIconCandidate(ctx, candidates)
	if found {
		return image, true, nil
	}
	if discoveredErr != nil {
		return Image{}, false, discoveredErr
	}
	if directErr != nil {
		return Image{}, false, directErr
	}
	if discoverErr != nil && isRemoteConnectionError(discoverErr) {
		return Image{}, false, discoverErr
	}
	return Image{}, false, nil
}

func (r *Resolver) fetchFirstDomainIconCandidate(ctx context.Context, candidates []string) (Image, bool, error) {
	var lastErr error
	unique := []string{}
	seen := map[string]struct{}{}
	for _, candidate := range candidates {
		if candidate = strings.TrimSpace(candidate); candidate == "" {
			continue
		}
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}
		unique = append(unique, candidate)
	}
	if len(unique) == 0 {
		return Image{}, false, nil
	}

	type result struct {
		image Image
		found bool
		err   error
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan result, len(unique))
	for _, candidate := range unique {
		candidate := candidate
		go func() {
			image, found, err := r.fetchRemoteAvatarImage(fetchCtx, "domain_icon", candidate)
			results <- result{image: image, found: found, err: err}
		}()
	}

	for range unique {
		result := <-results
		if result.err == nil && result.found {
			cancel()
			return result.image, true, nil
		}
		if result.err != nil && !errors.Is(result.err, context.Canceled) {
			lastErr = result.err
		}
	}
	if lastErr != nil {
		return Image{}, false, lastErr
	}
	return Image{}, false, nil
}

func domainIconFallbackURLs(domain string) []string {
	base := "https://" + domain
	return []string{
		base + "/favicon.ico",
		base + "/favicon.svg",
		base + "/favicon.png",
		base + "/apple-touch-icon.png",
		base + "/apple-touch-icon-precomposed.png",
		base + "/favicon-32x32.png",
		base + "/favicon-16x16.png",
	}
}

func (r *Resolver) discoverDomainIconURLs(ctx context.Context, domain string) (_ []string, err error) {
	defer recoverAvatarPanic("home page of "+domain, &err)
	rawURL := "https://" + domain + "/"
	if err := r.validateRemoteAvatarURL(ctx, rawURL); err != nil {
		return nil, err
	}
	client := *r.client
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return http.ErrUseLastResponse
		}
		return r.validateRemoteAvatarRedirect(req)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.2")
	req.Header.Set("User-Agent", "GoferMail/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("domain homepage returned %d", resp.StatusCode)
	}
	contentType := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if contentType != "" && contentType != "text/html" && contentType != "application/xhtml+xml" {
		return nil, nil
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTMLSize))
	if err != nil {
		return nil, err
	}
	baseURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		baseURL = resp.Request.URL.String()
	}
	return parseIconLinks(baseURL, data), nil
}

// recoverAvatarPanic, deferred, turns a panic while reading what into err and
// logs the stack. Senders choose what these lookups download, and they run in
// the background, where a panic ends Gofer for everyone.
func recoverAvatarPanic(what string, err *error) {
	if recovered := recover(); recovered != nil {
		log.Printf("avatar: %s: panicked: %v\n%s", what, recovered, debug.Stack())
		*err = fmt.Errorf("could not read the %s", what)
	}
}

func (r *Resolver) fetchRemoteAvatarImage(ctx context.Context, source, rawURL string) (_ Image, _ bool, err error) {
	defer recoverAvatarPanic("icon at "+rawURL, &err)
	if err := r.validateRemoteAvatarURL(ctx, rawURL); err != nil {
		return Image{}, false, err
	}
	client := *r.client
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return http.ErrUseLastResponse
		}
		return r.validateRemoteAvatarRedirect(req)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Image{}, false, err
	}
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif,image/svg+xml,image/x-icon,*/*;q=0.2")
	req.Header.Set("User-Agent", "GoferMail/1.0")

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errAvatarURLMustUseHTTPS) {
			return Image{}, false, nil
		}
		return Image{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Image{}, false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Image{}, false, fmt.Errorf("%s returned %d", source, resp.StatusCode)
	}

	contentType, ok := ImageContentType(resp.Header.Get("Content-Type"))
	if !ok {
		return Image{}, false, fmt.Errorf("%s returned non-image content type %q", source, resp.Header.Get("Content-Type"))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageSize+1))
	if err != nil {
		return Image{}, false, err
	}
	if len(data) == 0 {
		return Image{}, false, nil
	}
	if len(data) > maxImageSize {
		return Image{}, false, fmt.Errorf("%s image exceeds %d bytes", source, maxImageSize)
	}
	if contentType == "image/svg+xml" && !isSafeSVG(data) {
		return Image{}, false, fmt.Errorf("%s image is not safe SVG", source)
	}
	sourceURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		sourceURL = resp.Request.URL.String()
	}
	return Image{Data: data, ContentType: contentType, Source: source, SourceURL: sourceURL}, true, nil
}

func registrableDomain(domain string) (string, error) {
	domain = strings.ToLower(strings.Trim(strings.TrimSpace(domain), "."))
	if domain == "" {
		return "", nil
	}
	return publicsuffix.EffectiveTLDPlusOne(domain)
}

func isRemoteConnectionError(err error) bool {
	if err == nil {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func (r *Resolver) validateRemoteAvatarURL(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if u.Scheme != "https" {
		return errAvatarURLMustUseHTTPS
	}
	if u.Hostname() == "" {
		return fmt.Errorf("avatar url missing host")
	}
	ips, err := r.lookupIPAddr(ctx, u.Hostname())
	if err != nil {
		return err
	}
	if len(ips) == 0 {
		return fmt.Errorf("avatar url host has no addresses")
	}
	port := 443
	if u.Port() != "" {
		if port, err = strconv.Atoi(u.Port()); err != nil {
			return fmt.Errorf("avatar url port: %w", err)
		}
	}
	if r.privateTargetAllowed(ctx, u.Scheme, u.Hostname(), port) {
		return nil
	}
	for _, ip := range ips {
		if isPrivateIP(ip.IP) {
			return fmt.Errorf("avatar url resolves to private address")
		}
	}
	return nil
}

func (r *Resolver) validateRemoteAvatarRedirect(req *http.Request) error {
	if req == nil || req.URL == nil {
		return fmt.Errorf("avatar redirect url missing")
	}
	if req.URL.Scheme == "http" {
		req.URL.Scheme = "https"
		if req.URL.Port() == "80" {
			req.URL.Host = req.URL.Hostname()
		}
	}
	return r.validateRemoteAvatarURL(req.Context(), req.URL.String())
}

func isPrivateIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	return !ok || netguard.IsPrivate(addr)
}

func parseIconLinks(baseURL string, data []byte) []string {
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil
	}
	tokenizer := html.NewTokenizer(strings.NewReader(string(data)))
	icons := []string{}
	seen := map[string]struct{}{}
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return icons
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokenizer.Token()
			if !strings.EqualFold(token.Data, "link") {
				continue
			}
			rel := ""
			href := ""
			for _, attr := range token.Attr {
				switch strings.ToLower(attr.Key) {
				case "rel":
					rel = attr.Val
				case "href":
					href = attr.Val
				}
			}
			if !linkRelHasIcon(rel) || strings.TrimSpace(href) == "" {
				continue
			}
			parsed, err := url.Parse(strings.TrimSpace(href))
			if err != nil {
				continue
			}
			resolved := base.ResolveReference(parsed)
			if resolved.Scheme != "https" || resolved.Hostname() == "" {
				continue
			}
			raw := resolved.String()
			if _, ok := seen[raw]; ok {
				continue
			}
			icons = append(icons, raw)
			seen[raw] = struct{}{}
			if len(icons) >= 5 {
				return icons
			}
		}
	}
}

func linkRelHasIcon(rel string) bool {
	for _, part := range strings.Fields(strings.ToLower(rel)) {
		if part == "icon" || part == "shortcut" || part == "apple-touch-icon" || part == "mask-icon" {
			return true
		}
	}
	return false
}

func looksLikeSVG(data []byte) bool {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(data)), "\ufeff"))
	for {
		// lower only says what s starts with. Some letters change size in
		// lower case, so a place in it isn't the same place in s.
		lower := strings.ToLower(s)
		switch {
		case strings.HasPrefix(lower, "<?xml") || strings.HasPrefix(lower, "<?"):
			idx := strings.Index(s, "?>")
			if idx < 0 {
				return false
			}
			s = strings.TrimSpace(s[idx+2:])
		case strings.HasPrefix(lower, "<!--"):
			idx := strings.Index(s, "-->")
			if idx < 0 {
				return false
			}
			s = strings.TrimSpace(s[idx+3:])
		case strings.HasPrefix(lower, "<!doctype"):
			idx := strings.Index(s, ">")
			if idx < 0 {
				return false
			}
			s = strings.TrimSpace(s[idx+1:])
		default:
			return strings.HasPrefix(lower, "<svg")
		}
	}
}

func isSafeSVG(data []byte) bool {
	if !looksLikeSVG(data) {
		return false
	}
	lower := strings.ToLower(string(data))
	blocked := []string{
		"<script",
		"<foreignobject",
		"<iframe",
		"<object",
		"<embed",
		"<image",
		"javascript:",
		"data:text/html",
		"data:application/xhtml",
		"url(http:",
		"url(https:",
	}
	for _, token := range blocked {
		if strings.Contains(lower, token) {
			return false
		}
	}
	return !svgEventAttrPattern.Match(data)
}
