package notifications

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Browsers name their push service when they subscribe, so delivery never
// reaches a private address unless an administrator approved that server.
func TestPushDeliveryRefusesPrivateAddresses(t *testing.T) {
	contacted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { contacted = true }))
	defer server.Close()
	_, err := newPushHTTPClient(nil).Post(server.URL+"/push", "application/octet-stream", strings.NewReader("x"))
	if err == nil || !strings.Contains(err.Error(), "private network") || contacted {
		t.Fatalf("push to a private address: err=%v contacted=%v", err, contacted)
	}
}

// A push service on a private address that the subscriber's policies list
// under servers allowed on private addresses is reached; a delivery for
// nobody in particular still isn't.
func TestPushDeliveryReachesAnApprovedPrivateServer(t *testing.T) {
	contacted := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { contacted++ }))
	defer server.Close()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(u.Port())
	if err := db.AddPrivateTargetException(t.Context(), "http", u.Hostname(), port, "admin"); err != nil {
		t.Fatal(err)
	}
	client := newPushHTTPClient(db)

	request := func(userID string) error {
		ctx := t.Context()
		if userID != "" {
			ctx = withPushRecipient(ctx, userID)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/push", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := request(""); err == nil || contacted != 0 {
		t.Fatalf("delivery for nobody: err=%v contacted=%d", err, contacted)
	}
	if err := request("default"); err != nil || contacted != 1 {
		t.Fatalf("delivery to an approved server: err=%v contacted=%d", err, contacted)
	}
}
