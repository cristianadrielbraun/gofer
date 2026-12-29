package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
)

// sendingJMAPServer is a JMAP server just able to send: the login's own
// account a1 and a shared mailbox's account a2, support@example.com, each
// with Drafts and Sent and the identities the test gives it. It records the
// account each message was sent through.
type sendingJMAPServer struct {
	*httptest.Server
	mu sync.Mutex
	// identities are the addresses each account may send as.
	identities map[string][]string
	// sharedSubmission lets the login send from a2.
	sharedSubmission bool
	sentThrough      []string
}

func newSendingJMAPServer(t *testing.T, identities map[string][]string, sharedSubmission bool) *sendingJMAPServer {
	t.Helper()
	f := &sendingJMAPServer{identities: identities, sharedSubmission: sharedSubmission}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *sendingJMAPServer) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/.well-known/jmap":
		shared := map[string]any{jmap.CapabilityMail: map[string]any{}}
		if f.sharedSubmission {
			shared[jmap.CapabilitySubmission] = map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"capabilities": map[string]any{jmap.CapabilityCore: map[string]any{}, jmap.CapabilityMail: map[string]any{}, jmap.CapabilitySubmission: map[string]any{}},
			"accounts": map[string]any{
				"a1": map[string]any{"name": "owner", "isPersonal": true, "accountCapabilities": map[string]any{jmap.CapabilityMail: map[string]any{}, jmap.CapabilitySubmission: map[string]any{}}},
				"a2": map[string]any{"name": "support@example.com", "isPersonal": false, "accountCapabilities": shared},
			},
			"primaryAccounts": map[string]string{jmap.CapabilityMail: "a1", jmap.CapabilitySubmission: "a1"},
			// Built from the request, for a fixture serving this handler at an
			// address of its own.
			"apiUrl": "http://" + r.Host + "/api", "uploadUrl": "http://" + r.Host + "/upload/{accountId}/", "state": "s",
		})
	case strings.HasPrefix(r.URL.Path, "/upload/"):
		account := strings.Trim(strings.TrimPrefix(r.URL.Path, "/upload/"), "/")
		_ = json.NewEncoder(w).Encode(map[string]any{"accountId": account, "blobId": "blob-" + account, "type": "message/rfc822", "size": 1})
	case r.URL.Path == "/api":
		var request struct {
			MethodCalls [][3]json.RawMessage `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		responses := []any{}
		f.mu.Lock()
		for _, call := range request.MethodCalls {
			var name, callID string
			var args struct {
				AccountID string `json:"accountId"`
			}
			_ = json.Unmarshal(call[0], &name)
			_ = json.Unmarshal(call[1], &args)
			_ = json.Unmarshal(call[2], &callID)
			result := map[string]any{"accountId": args.AccountID}
			switch name {
			case "Identity/get":
				list := []any{}
				for i, address := range f.identities[args.AccountID] {
					list = append(list, map[string]string{"id": fmt.Sprintf("%s-identity-%d", args.AccountID, i), "email": address, "name": ""})
				}
				result["state"], result["list"] = "i", list
			case "Mailbox/get":
				result["state"], result["notFound"] = "m", []string{}
				result["list"] = []any{
					map[string]any{"id": "drafts", "name": "Drafts", "role": "drafts"},
					map[string]any{"id": "sent", "name": "Sent", "role": "sent"},
				}
			case "Email/import":
				// Sending imports the message as "draft", filing a copy as "email".
				result["created"] = map[string]any{"draft": map[string]string{"id": "e-sent"}, "email": map[string]string{"id": "e-sent"}}
			case "Email/query":
				result["ids"] = []string{}
			case "Email/get":
				result["list"] = []any{}
			case "EmailSubmission/set":
				f.sentThrough = append(f.sentThrough, args.AccountID)
				result["created"] = map[string]any{"send": map[string]string{"id": "submission"}}
			default:
				result = map[string]any{"type": "unknownMethod"}
				name = "error"
			}
			responses = append(responses, []any{name, result, callID})
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": responses, "sessionState": "s"})
	default:
		http.NotFound(w, r)
	}
}
