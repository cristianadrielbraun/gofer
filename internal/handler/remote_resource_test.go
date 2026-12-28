package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/netguard"
)

func countingServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

func approveOnly(server *httptest.Server) func(context.Context, string, string, int) bool {
	u, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(u.Port())
	return func(_ context.Context, protocol, host string, p int) bool {
		return protocol == "http" && host == u.Hostname() && p == port
	}
}

// Remote image addresses come from the sender, so loading images must not
// reach the Gofer server's own network unless an administrator allowed it.
func TestRemoteResourceDownloaderRefusesPrivateTargets(t *testing.T) {
	internal, internalHits := countingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("internal data")) })

	if _, err := newRemoteResourceDownloader(nil)(t.Context(), internal.URL+"/admin"); !netguard.IsBlocked(err) {
		t.Fatalf("download error = %v, want a private target refusal", err)
	}
	if internalHits.Load() != 0 {
		t.Fatal("the private server was contacted")
	}

	data, err := newRemoteResourceDownloader(approveOnly(internal))(t.Context(), internal.URL+"/logo.png")
	if err != nil || string(data) != "internal data" {
		t.Fatalf("approved download = %q, %v", data, err)
	}

	redirector, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+"/admin", http.StatusFound)
	})
	before := internalHits.Load()
	if _, err := newRemoteResourceDownloader(approveOnly(redirector))(t.Context(), redirector.URL+"/image.png"); !netguard.IsBlocked(err) {
		t.Fatalf("redirected download error = %v, want a private target refusal", err)
	}
	if internalHits.Load() != before {
		t.Fatal("a redirect reached an unapproved private server")
	}

	if _, err := newRemoteResourceDownloader(nil)(t.Context(), "file:///etc/passwd"); err == nil {
		t.Fatal("downloaded a file URL")
	}
}

// Some image servers refuse the name Go's library gives itself, and some
// also a request that doesn't say which types and languages it takes. Gofer
// sends all three, also to the server a redirect leads to.
func TestRemoteResourceDownloaderNamesGofer(t *testing.T) {
	pickyServer := func(w http.ResponseWriter, r *http.Request) {
		if agent := r.UserAgent(); agent != "Mozilla/5.0 (compatible; Gofer)" {
			http.Error(w, "unknown client "+agent, http.StatusForbidden)
			return
		}
		if r.Header.Get("Accept") != "*/*" || r.Header.Get("Accept-Language") != "*" {
			http.Error(w, "incomplete request", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/moved.png" {
			http.Redirect(w, r, "/logo.png", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("image"))
	}
	server, _ := countingServer(t, pickyServer)
	download := newRemoteResourceDownloader(approveOnly(server))
	for _, path := range []string{"/logo.png", "/moved.png"} {
		if data, err := download(t.Context(), server.URL+path); err != nil || string(data) != "image" {
			t.Errorf("download %s = %q, %v", path, data, err)
		}
	}
}

// Addresses in mail can have spaces and other characters that browsers
// percent-encode before they ask for the image. Servers refuse a request
// with them left as they are.
func TestRemoteResourceDownloaderEncodesAddressesLikeABrowser(t *testing.T) {
	var requested atomic.Value
	server, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		requested.Store(r.RequestURI)
		_, _ = w.Write([]byte("image"))
	})
	download := newRemoteResourceDownloader(approveOnly(server))
	for _, tc := range []struct {
		name, path, want string
	}{
		{"space in query", "/main.jpg?version=2026-11-30 02:31:40.474297", "/main.jpg?version=2026-11-30%2002:31:40.474297"},
		{"already encoded", "/main.jpg?version=2026-11-30%2002:31:40&size=a+b", "/main.jpg?version=2026-11-30%2002:31:40&size=a+b"},
		{"quotes, brackets and accents in query", `/main.jpg?title="Café"<b>&note='new'`, "/main.jpg?title=%22Caf%C3%A9%22%3Cb%3E&note=%27new%27"},
		{"space in path", "/new arrivals/main.jpg?v=1", "/new%20arrivals/main.jpg?v=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requested.Store("")
			data, err := download(t.Context(), server.URL+tc.path)
			if err != nil || string(data) != "image" {
				t.Fatalf("download = %q, %v; want the image", data, err)
			}
			if got := requested.Load(); got != tc.want {
				t.Fatalf("server was asked for %q, want %q", got, tc.want)
			}
		})
	}
}
