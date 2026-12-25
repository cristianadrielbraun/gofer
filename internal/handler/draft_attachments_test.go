package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// testDraftFiles are the files of a draft by name, with their content.
var testDraftFiles = map[string]string{"menu.pdf": "Soup", "map.png": "\x89PNG\r\n\x1a\nmap"}

// draftWithFiles saves a draft with an attached file and an image in its
// text, as a compose window that uploaded both does.
func (f *providerDrafts) draftWithFiles(t *testing.T) url.Values {
	t.Helper()
	form := url.Values{
		"account_id": {"victim-account"}, "draft_id": {"<lunch@example.com>"}, "to": {"alex@example.com"}, "subject": {"Lunch"},
		"body": {"Lunch?"}, "html_body": {`<p>Lunch?</p><img src="cid:map@gofer">`}, "compose_format": {"html"},
		"attachment_filename": {"menu.pdf"}, "attachment_content_type": {"application/pdf"}, "attachment_size": {"4"},
		"inline_attachment_filename": {"map.png"}, "inline_attachment_content_type": {"image/png"}, "inline_attachment_size": {"11"}, "inline_attachment_cid": {"map@gofer"},
	}
	for field, name := range map[string]string{"attachment_id": "menu.pdf", "inline_attachment_id": "map.png"} {
		id, _, err := f.h.blobStore.StoreComposeAttachment(t.Context(), "owner", name, strings.NewReader(testDraftFiles[name]))
		if err != nil {
			t.Fatal(err)
		}
		form.Set(field, id)
	}
	f.save(t, form)
	return form
}

// reopen replaces the form's files with those the draft opens with, named as
// app.js names them.
func (f *providerDrafts) reopen(t *testing.T, form url.Values) map[string]any {
	t.Helper()
	draft := openTestDraft(t, f.h, f.db, "Lunch")
	for field := range form {
		if strings.Contains(field, "attachment_") {
			form.Del(field)
		}
	}
	form.Set("draft_version", fmt.Sprint(draft["draft_version"]))
	for list, inline := range map[string]string{"attachments": "", "inline_images": "inline_"} {
		files, _ := draft[list].([]any)
		if len(files) != 1 {
			t.Fatalf("draft opened with %s = %v", list, draft[list])
		}
		file := files[0].(map[string]any)
		field := inline + "attachment_"
		if file["existing"] == true {
			field = "existing_" + field
		} else {
			form.Set(field+"filename", fmt.Sprint(file["filename"]))
			form.Set(field+"content_type", fmt.Sprint(file["content_type"]))
			form.Set(field+"size", fmt.Sprint(file["size"]))
		}
		form.Set(field+"id", fmt.Sprint(file["id"]))
		if inline != "" {
			form.Set(field+"cid", fmt.Sprint(file["content_id"]))
		}
	}
	return draft
}

// A save and a sync both replace the attachments stored for a draft. A window
// that reopened the draft keeps its files through any number of either.
func TestReopenedDraftKeepsItsFiles(t *testing.T) {
	for _, provider := range []string{providers.ProviderIMAP, providers.ProviderGmail, providers.ProviderOutlook, providers.ProviderJMAP} {
		t.Run(provider, func(t *testing.T) {
			f := newProviderDrafts(t, provider)
			synced := time.Date(2026, 3, 2, 9, 30, 15, 0, time.UTC)
			readBack := func() {
				synced = synced.Add(time.Minute)
				if provider != providers.ProviderIMAP {
					f.readBack(t, "Lunch", synced)
				}
				if provider != providers.ProviderOutlook {
					return
				}
				// Outlook lists the files with IDs of its own, to download when
				// needed.
				if err := f.db.ReplaceAttachmentsInternal(t.Context(), f.localID(t), []storage.AttachmentRow{
					{Filename: "menu.pdf", ContentType: "application/pdf", SizeBytes: 4, ProviderRemoteID: "menu.pdf"},
					{Filename: "map.png", ContentType: "image/png", SizeBytes: 11, ProviderRemoteID: "map.png", Inline: true, ContentID: "map@gofer"},
				}); err != nil {
					t.Fatal(err)
				}
			}
			form := f.draftWithFiles(t)
			readBack()
			draft := f.reopen(t, form)
			image := draft["inline_images"].([]any)[0].(map[string]any)
			for _, body := range []string{"Lunch at one?", "Lunch at two?"} {
				readBack()
				form.Set("body", body)
				form.Set("html_body", "<p>"+body+`</p><img src="cid:map@gofer">`)
				f.save(t, form)
			}
			readBack()

			// The image still shows in the window.
			path := fmt.Sprint(image["preview_url"])
			req := httptest.NewRequest(http.MethodGet, path, nil)
			parts := strings.Split(path, "/")
			req.SetPathValue("id", parts[len(parts)-2])
			rec := httptest.NewRecorder()
			if strings.HasPrefix(path, "/compose/") {
				f.h.handleComposeAttachmentPreview(rec, ownerRequest(req))
			} else {
				f.h.handleAttachmentPreview(rec, ownerRequest(req))
			}
			if rec.Code != http.StatusOK || rec.Body.String() != testDraftFiles["map.png"] {
				t.Errorf("image %s = %d %q", path, rec.Code, rec.Body)
			}

			send, _ := queuedComposeSend(t, f.h, f.db, form)
			if parts := mimeParts(t, send.MIMEData); parts["application/pdf"] != testDraftFiles["menu.pdf"] || parts["image/png"] != testDraftFiles["map.png"] || !strings.Contains(parts["text/html"], "Lunch at two?") {
				t.Errorf("sent %q", parts)
			}
		})
	}
}

// A file that can't be read now, such as one still at Outlook while Outlook is
// down, doesn't keep the draft from opening.
func TestReopenedDraftWithAMissingFileStillOpens(t *testing.T) {
	f := newProviderDrafts(t, providers.ProviderIMAP)
	f.draftWithFiles(t)
	email, err := f.db.GetEmailByIDInternal(t.Context(), fmt.Sprint(f.localID(t)))
	if err != nil {
		t.Fatal(err)
	}
	var missing int64
	for _, file := range email.Attachments {
		if !file.Inline {
			missing = file.ID
			if err := os.Remove(file.StoragePath); err != nil {
				t.Fatal(err)
			}
		}
	}
	files, _ := openTestDraft(t, f.h, f.db, "Lunch")["attachments"].([]any)
	if len(files) != 1 {
		t.Fatalf("attachments = %v", files)
	}
	if file := files[0].(map[string]any); file["existing"] != true || fmt.Sprint(file["id"]) != fmt.Sprint(missing) || file["filename"] != "menu.pdf" {
		t.Fatalf("attachment = %v", file)
	}
}

// The copies a window left behind go after a day, once another draft opens.
// Files a saved draft has stay for as long as it has them.
func TestOpeningADraftRemovesOldCopies(t *testing.T) {
	f := newProviderDrafts(t, providers.ProviderIMAP)
	saved := f.draftWithFiles(t)
	copied := url.Values{"account_id": {"victim-account"}}
	f.reopen(t, copied)
	yesterday := time.Now().Add(-25 * time.Hour)
	for _, form := range []url.Values{saved, copied} {
		for _, field := range []string{"attachment_id", "inline_attachment_id"} {
			path, err := f.h.blobStore.ComposeAttachmentPath("owner", form.Get(field))
			if err != nil {
				t.Fatalf("%s: %v", field, err)
			}
			if err := os.Chtimes(path, yesterday, yesterday); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.reopen(t, url.Values{})
	for _, field := range []string{"attachment_id", "inline_attachment_id"} {
		if _, err := f.h.blobStore.ComposeAttachmentPath("owner", copied.Get(field)); err == nil {
			t.Errorf("old copy of %s is still there", field)
		}
		if _, err := f.h.blobStore.ComposeAttachmentPath("owner", saved.Get(field)); err != nil {
			t.Errorf("the draft's own %s is gone", field)
		}
	}
}
