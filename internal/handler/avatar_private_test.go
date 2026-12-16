package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"testing"

	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Provider pictures and sender pictures reach a server on a private address
// once an administrator lists it under servers allowed on private addresses,
// as remote images in mail do.
func TestAvatarRequestsFollowPrivateServerExceptions(t *testing.T) {
	contacted := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { contacted++ }))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(u.Port())

	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	keepDAVServerPolicy(t)
	h := New(db, nil, mailpkg.NewSyncOrchestrator(db, nil, nil, nil), nil, nil, "")

	get := func() error {
		resp, err := h.providerAvatarHTTPClient.Get(server.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get(); err == nil || contacted != 0 {
		t.Fatalf("provider picture without an exception: err=%v contacted=%d", err, contacted)
	}
	if sharedPrivateTargetAllowed(db)(t.Context(), "http", u.Hostname(), port) {
		t.Fatal("sender pictures approved a server nobody listed")
	}

	if err := db.AddPrivateTargetException(t.Context(), "http", u.Hostname(), port, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := get(); err != nil || contacted != 1 {
		t.Fatalf("provider picture with an exception: err=%v contacted=%d", err, contacted)
	}
	if !sharedPrivateTargetAllowed(db)(t.Context(), "http", u.Hostname(), port) {
		t.Fatal("sender pictures don't follow the Default policy's exceptions")
	}
}
