package handler

import (
	"bytes"
	"encoding/base64"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// An attachment arrives as base64 in the call, so the endpoint reads a request
// big enough for the largest one, and no bigger.
func TestMCPSendsAnAttachmentLargerThanTheSDKsRequestLimit(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	send := func(content []byte) (map[string]any, bool, string) {
		return call("send_message", map[string]any{
			"from": "owner@example.com", "to": []string{"alex@example.com"}, "subject": "Photos", "body": "Attached.",
			"attachments": []map[string]any{{"filename": "photos.bin", "content_base64": base64.StdEncoding.EncodeToString(content)}},
		})
	}
	content := make([]byte, 5<<20)
	rand.NewChaCha8([32]byte{}).Read(content)

	out, isErr, text := send(content)
	if isErr {
		t.Fatalf("send_message: %s", text)
	}
	queued, err := db.GetOutgoingSend(t.Context(), out["send_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	// The MIME part is the same base64, in lines.
	mime := strings.ReplaceAll(string(queued.MIMEData), "\r\n", "")
	if !strings.Contains(mime, base64.StdEncoding.EncodeToString(content)) {
		t.Fatal("the attachment did not arrive whole")
	}

	if _, isErr, text := send(make([]byte, composeAttachmentMaxBytes+1)); !isErr || !strings.Contains(text, "photos.bin") {
		t.Fatalf("an attachment over the limit: %v %s", isErr, text)
	}
}

func TestMCPRefusesARequestOverItsLimit(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeMailSend}})
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte(" "), int(mcpMaxRequestBytes)+1)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+httpguard.MCPPath, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		answer, _ := io.ReadAll(resp.Body)
		t.Fatalf("a request over the limit = %d: %s", resp.StatusCode, answer)
	}
}

// Who may send so much is settled before any of it is read.
func TestMCPRefusesAStrangerWithoutReadingTheBody(t *testing.T) {
	h, _, _ := mcpTestServer(t)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	served := h.auth.Middleware(h.LocaleMiddleware(mux))
	for _, authorization := range []string{"", "Bearer not-a-token"} {
		var read int64
		body := &countingReader{r: zeroReader{}, n: &read}
		req := httptest.NewRequest(http.MethodPost, httpguard.MCPPath, body)
		req.ContentLength = mcpMaxRequestBytes
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		answer := httptest.NewRecorder()
		served.ServeHTTP(answer, req)
		if answer.Code != http.StatusUnauthorized || read != 0 {
			t.Fatalf("authorization %q: status %d after reading %d bytes", authorization, answer.Code, read)
		}
	}
}
