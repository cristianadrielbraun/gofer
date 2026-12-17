package views

import (
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// While a download runs, the progress asks again for itself only. The form
// around it targets itself, and htmx passes that down: without a target of
// its own, the progress replaced the whole form and left the dialog empty.
func TestKeepContentProgressAsksAgainInPlace(t *testing.T) {
	data := KeepContentData{AccountID: "acct-1", Level: models.KeepContentAll, Running: true, Progress: storage.KeptContentProgress{Kept: 423, Wanted: 738}}
	var out strings.Builder
	if err := KeepContentForm(data).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(out.String(), `id="keep-content-progress-acct-1"`)
	if !ok {
		t.Fatal("no progress in the form")
	}
	tag, _, _ := strings.Cut(rest, ">")
	if !strings.Contains(tag, `hx-get="/api/accounts/acct-1/keep-content/progress"`) || !strings.Contains(tag, `hx-target="this"`) {
		t.Fatalf("progress tag = %s, want it to ask again with its own target", tag)
	}
}
