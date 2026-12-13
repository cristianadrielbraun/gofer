package avatar

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

// A picture server on a private address is reached only when the private
// policy approves that exact server, both when the address is checked and
// when the connection is made.
func TestAvatarRequestsFollowThePrivatePolicy(t *testing.T) {
	contacted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { contacted = true }))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	serverPort, _ := strconv.Atoi(u.Port())

	r := NewResolver()
	r.lookupIPAddr = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("198.18.0.5")}}, nil
	}
	if err := r.validateRemoteAvatarURL(t.Context(), "https://pictures.example.com/a.png"); err == nil {
		t.Fatal("a reserved address passed without an approval")
	}
	if resp, err := r.client.Get(server.URL); err == nil || contacted {
		if resp != nil {
			resp.Body.Close()
		}
		t.Fatalf("reached a private server without an approval: err=%v contacted=%v", err, contacted)
	}

	r.SetPrivatePolicy(func(_ context.Context, protocol, host string, port int) bool {
		return (protocol == "https" && host == "pictures.example.com" && port == 443) ||
			(protocol == "http" && host == u.Hostname() && port == serverPort)
	})
	if err := r.validateRemoteAvatarURL(t.Context(), "https://pictures.example.com/a.png"); err != nil {
		t.Fatalf("approved server refused: %v", err)
	}
	if err := r.validateRemoteAvatarURL(t.Context(), "https://other.example.com/a.png"); err == nil {
		t.Fatal("a server the policy doesn't name passed")
	}
	resp, err := r.client.Get(server.URL)
	if err != nil || !contacted {
		t.Fatalf("approved private server: err=%v contacted=%v", err, contacted)
	}
	resp.Body.Close()
}
