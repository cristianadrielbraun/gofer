package views

import (
	"bytes"
	"testing"

	"golang.org/x/net/html"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// Each message's menu can block its sender's remote images. The item is
// hidden until the message's body reports that they show without asking.
func TestMessageMenuHoldsTheBlockSenderItemHidden(t *testing.T) {
	email := &models.Email{ID: "1", Subject: "Note"}
	thread := []models.ThreadItem{{ID: "1"}, {ID: "2", BodyCached: true}}
	var out bytes.Buffer
	if err := MailViewContent(email, thread, nil).Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(&out)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	for n := range doc.Descendants() {
		if !attr(n, "data-block-remote-sender") {
			continue
		}
		id := attrValue(n, "data-block-remote-sender")
		found[id]++
		if !attr(n, "hidden") {
			t.Errorf("message %s offers to block its sender before its body reports", id)
		}
		scope := n.Parent
		for scope != nil && !attr(scope, "data-mail-message-scope") {
			scope = scope.Parent
		}
		if scope == nil || attrValue(scope, "data-mail-message-scope") != id {
			t.Errorf("message %s: the page can't find its item", id)
		}
	}
	if len(found) != 2 || found["1"] != 1 || found["2"] != 1 {
		t.Fatalf("items = %v, want one for each message", found)
	}
}
