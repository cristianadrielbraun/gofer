package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func TestMailListThreadExpansionState(t *testing.T) {
	for _, view := range []string{"cards", "table"} {
		for _, count := range []int{1, 3} {
			html := renderForTest(t, func(out *bytes.Buffer) error {
				return MailListItem(nil, models.Email{ID: "m1", ThreadCount: count}, 0, nil, "", view).Render(context.Background(), out)
			})
			want := 0
			if count > 1 {
				want = 2 // Both the row link and the count button announce the state.
			}
			if got := strings.Count(html, `aria-expanded="false"`); got != want {
				t.Errorf("%s with %d messages has %d collapsed controls, want %d", view, count, got, want)
			}
		}
	}
}
