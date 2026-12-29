package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// startEndlessServer is a JMAP server that always has more contacts and
// events: each answer names size new ones, whatever limit it was given.
func startEndlessServer(t *testing.T, size int) *models.AccountConfig {
	t.Helper()
	var server *httptest.Server
	named := 0
	ids := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			named++
			out[i] = fmt.Sprint("c", named)
		}
		return out
	}
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/jmap" {
			_, _ = io.WriteString(w, `{"capabilities": {"urn:ietf:params:jmap:core": {}, "urn:ietf:params:jmap:contacts": {}, "urn:ietf:params:jmap:calendars": {}},
			  "accounts": {"a1": {"name": "nadia"}}, "primaryAccounts": {"urn:ietf:params:jmap:contacts": "a1", "urn:ietf:params:jmap:calendars": "a1"},
			  "apiUrl": "`+server.URL+`/api/", "state": "s"}`)
			return
		}
		var request struct {
			MethodCalls [][]json.RawMessage `json:"methodCalls"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		var name string
		_ = json.Unmarshal(request.MethodCalls[0][0], &name)
		answer := map[string]any{"accountId": "a1", "state": "s1", "list": []any{}, "notFound": []any{}}
		switch {
		case strings.HasSuffix(name, "/query"):
			answer = map[string]any{"accountId": "a1", "ids": ids(size)}
		case strings.HasSuffix(name, "/changes"):
			// Once almost at the limit, it goes on with nothing at all.
			n := 0
			if named+size < jmapPullMaxItems {
				n = size
			}
			answer = map[string]any{"accountId": "a1", "oldState": "s", "updated": ids(n), "newState": fmt.Sprint("s", time.Now().UnixNano()), "hasMoreChanges": true}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": []any{[]any{name, answer, "0"}}, "sessionState": "s"})
	}))
	t.Cleanup(server.Close)
	return &models.AccountConfig{Provider: "jmap", JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "nadia@example.test", JMAPAllowPlaintext: true, JMAPAllowPrivate: true}
}

func TestPullsEndWhenTheServerDoesNot(t *testing.T) {
	for name, pull := range map[string]func(context.Context, *models.AccountConfig) error{
		"every contact": func(ctx context.Context, cfg *models.AccountConfig) error {
			_, err := PullJMAPContacts(ctx, cfg, "secret", "", []string{"book-home"})
			return err
		},
		"changed contacts": func(ctx context.Context, cfg *models.AccountConfig) error {
			_, err := PullJMAPContacts(ctx, cfg, "secret", "s0", []string{"book-home"})
			return err
		},
		"calendar events": func(ctx context.Context, cfg *models.AccountConfig) error {
			_, err := PullJMAPCalendarEvents(ctx, cfg, "secret", "work", time.Time{}, time.Time{})
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		err := pull(ctx, startEndlessServer(t, 24990))
		cancel()
		if err == nil || !strings.Contains(err.Error(), "lists more than 100000") {
			t.Errorf("%s: %v, want an error naming the limit", name, err)
		}
	}
}
