package views

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// Every button of the reader's toolbar carries its name as text: Express shows
// it under the icon, and screen readers have no other name for most of them.
func TestReaderToolbarButtonsCarryTheirNames(t *testing.T) {
	button := regexp.MustCompile(`(?s)<button[^>]*>.*?</button>`)
	label := regexp.MustCompile(`<span class="mail-view-action-label sr-only"[^>]*>([^<]+)</span>`)
	names := func(t *testing.T, email *models.Email) string {
		t.Helper()
		var out bytes.Buffer
		if err := MailViewHeader(email, nil).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, b := range button.FindAllString(out.String(), -1) {
			if strings.Contains(b, "mobile-back-button") {
				continue
			}
			var texts []string
			for _, m := range label.FindAllStringSubmatch(b, -1) {
				texts = append(texts, m[1])
			}
			got = append(got, strings.Join(texts, "/"))
		}
		return strings.Join(got, ", ")
	}

	for name, tc := range map[string]struct {
		email models.Email
		want  string
	}{
		"message": {models.Email{ID: "1", IsRead: true}, "Delete, Archive, Move, Spam, Star, Tags, Unread/Read"},
		"thread":  {models.Email{ID: "1", ThreadID: "t", ThreadCount: 3}, "Delete, Archive, Move, Spam, Star, Tags, Unread/Read"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := names(t, &tc.email); got != tc.want {
				t.Fatalf("toolbar names = %q, want %q", got, tc.want)
			}
		})
	}
}

// The read button holds both names, so its state must say which one shows.
func TestReaderToolbarReadButtonNamesFollowItsState(t *testing.T) {
	var out bytes.Buffer
	if err := MailViewHeader(&models.Email{ID: "1", IsRead: true}, nil).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`data-is-read="true"`,
		`data-when-read="true">Unread</span>`,
		`data-when-read="false">Read</span>`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("read button is missing %s", want)
		}
	}
}
