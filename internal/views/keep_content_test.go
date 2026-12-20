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

// "Download anyway" shows beside mail over the size limit only when the
// owner's policies allow it.
func TestKeepContentOffersDownloadAnywayWhenAllowed(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		data := KeepContentData{AccountID: "acct-1", Level: models.KeepContentAll, MaxLevel: models.KeepContentAll, MaxBytes: 25 << 20, OverLimit: allowed,
			Progress: storage.KeptContentProgress{Kept: 10, Wanted: 10, TooBig: 2}}
		var out strings.Builder
		if err := KeepContentProgress(data).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), "data-keep-content-over-limit"); got != allowed {
			t.Fatalf("allowed %v: Download anyway shown %v", allowed, got)
		}
		if !strings.Contains(out.String(), "data-keep-content-too-big") {
			t.Fatalf("allowed %v: mail over the limit not listed", allowed)
		}
	}
}
