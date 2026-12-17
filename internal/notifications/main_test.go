package notifications

import (
	"os"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/handler"
	"github.com/cristianadrielbraun/gofer/internal/netguard/netguardtest"
)

// The push tests start the same Gofer as the end-to-end tests in
// internal/e2e, so they set up the network the same way.
func TestMain(m *testing.M) {
	netguardtest.FollowDefaultTransport()
	handler.RequireDAVProxyChoiceForTests()
	os.Exit(m.Run())
}
