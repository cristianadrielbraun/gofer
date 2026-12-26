package views

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// A message whose body is still to be downloaded asks for its files when the
// body reports its height. Its list is in the page, empty, for them to go in.
func TestMailViewAsksForAttachmentsThatComeWithTheBody(t *testing.T) {
	file := models.Attachment{ID: 1, Filename: "plan.pdf", ContentType: "application/pdf"}
	image := models.Attachment{ID: 2, Filename: "sun.png", ContentType: "image/png", Inline: true}
	email := &models.Email{ID: "1", Subject: "Note"}
	alone := &models.Email{ID: "4", Subject: "Note", BodyCached: true, Attachments: []models.Attachment{image}}
	thread := []models.ThreadItem{
		{ID: "1"},
		{ID: "2", BodyCached: true, Attachments: []models.Attachment{file, image}},
		{ID: "3", BodyCached: true, Attachments: []models.Attachment{image}},
	}
	for _, tc := range []struct {
		name   string
		email  *models.Email
		thread []models.ThreadItem
		asks   map[string]bool
		files  map[string]int
	}{
		{"alone, not here yet", email, nil, map[string]bool{"1": true}, map[string]int{"1": 0}},
		{"alone, only a body image", alone, nil, map[string]bool{"4": false}, map[string]int{"4": 0}},
		{"conversation", email, thread, map[string]bool{"1": true, "2": false, "3": false}, map[string]int{"1": 0, "2": 1, "3": 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := MailViewContent(tc.email, tc.thread, nil).Render(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			doc, err := html.Parse(strings.NewReader(out.String()))
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for n := range doc.Descendants() {
				if !attr(n, "data-mail-attachments") {
					continue
				}
				id := attrValue(n, "data-mail-attachments")
				seen[id] = true
				if asks := attrValue(n, "hx-get") == "/email/"+id+"/attachments"; asks != tc.asks[id] {
					t.Errorf("message %s asks for its files = %v, want %v", id, asks, tc.asks[id])
				}
				files := 0
				for child := n.FirstChild; child != nil; child = child.NextSibling {
					files++
				}
				// The list has nothing at all in it, not even space, for
				// empty:hidden to leave it out.
				if files != tc.files[id] {
					t.Errorf("message %s has %d nodes in its list, want %d", id, files, tc.files[id])
				}
				// The body's report is heard where the list waits for it.
				body := n.Parent
				for body != nil && !strings.Contains(attrValue(body, "class"), "mail-view-content") {
					body = body.Parent
				}
				if body == nil || !hasBodyFrame(body, id) {
					t.Errorf("message %s: its body isn't beside its list", id)
				}
			}
			if len(seen) != len(tc.files) {
				t.Errorf("lists = %v, want one for each of %d messages", seen, len(tc.files))
			}
		})
	}
}

func TestMailViewAttachmentPosition(t *testing.T) {
	files := []models.Attachment{
		{ID: 1, Filename: "plan.pdf", ContentType: "application/pdf"},
		{ID: 2, Filename: "sun.png", ContentType: "image/png", Inline: true},
	}
	email := &models.Email{ID: "1", Subject: "Note", Attachments: files}
	thread := []models.ThreadItem{{ID: "1", Attachments: files}, {ID: "2"}}
	for _, tc := range []struct {
		name     string
		thread   []models.ThreadItem
		setting  string
		atBottom bool
	}{
		{name: "default"},
		{name: "top", setting: "top"},
		{name: "invalid", setting: "invalid"},
		{name: "bottom", setting: "bottom", atBottom: true},
		{name: "thread bottom", thread: thread, setting: "bottom", atBottom: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			settings := map[string]string{"attachment_position": tc.setting}
			if err := MailViewContent(email, tc.thread, settings).Render(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			page := out.String()
			trayMarker := `data-mail-attachments="1"`
			tray := strings.Index(page, trayMarker)
			body := strings.Index(page, "data-email-body-frame")
			count := strings.Index(page, `id="mail-attachment-count-1"`)
			if strings.Count(page, trayMarker) != 1 || body < 0 {
				t.Fatal("expected one attachment tray and a body")
			}
			if tc.atBottom {
				if count < 0 || count >= body || body >= tray || !strings.Contains(page, "1 attachment") {
					t.Fatal("expected the visible attachment count, body, then tray")
				}
			} else if count >= 0 || tray >= body {
				t.Fatal("expected the attachment tray before the body and no separate count")
			}
		})
	}
	var refresh bytes.Buffer
	if err := MailViewAttachmentRefresh(email.ID, files, true).Render(t.Context(), &refresh); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="mail-attachment-count-1"`, `hx-swap-oob="true"`, "1 attachment"} {
		if !strings.Contains(refresh.String(), want) {
			t.Errorf("lazy attachment response lost %q", want)
		}
	}
}

func hasBodyFrame(root *html.Node, id string) bool {
	for n := range root.Descendants() {
		if attr(n, "data-email-body-frame") && attrValue(n, "data-email-id") == id {
			return true
		}
	}
	return false
}
