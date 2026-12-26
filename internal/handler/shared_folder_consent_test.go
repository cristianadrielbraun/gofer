package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"golang.org/x/oauth2"
)

// A folder change in a shared mailbox after the account's shared mail
// permission was withdrawn says so, not that the mailbox is turned off.
func TestSharedFolderChangeAfterConsentIsWithdrawn(t *testing.T) {
	db := outlookTokenTestDB(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"fresh","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
	}))
	defer server.Close()
	h := &Handler{db: db, mailboxAuth: mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)}
	_, err := h.outlookFolderAPI("default", "acc", "sales@example.com").token(context.Background(), false)
	rec := httptest.NewRecorder()
	writeFolderError(rec, httptest.NewRequest(http.MethodPost, "/", nil), "rename the folder", err)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Allow shared mail again") {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
}
