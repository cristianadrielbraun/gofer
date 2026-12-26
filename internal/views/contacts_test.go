package views

import (
	"bytes"
	"context"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func TestContactsDetailShowsSyncQueuedNotice(t *testing.T) {
	var out bytes.Buffer
	contact := models.Contact{ID: "contact-1", Name: "Jane", Email: "jane@example.com"}
	if err := ContactsDetail(&contact, nil, false, true, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("ContactsDetail.Render() error = %v", err)
	}
	html := out.String()
	if !strings.Contains(html, "Sync queued") {
		t.Fatalf("rendered detail missing sync queued notice: %s", html)
	}
}

func TestContactsListCountUsesStableThemeAwareGeometry(t *testing.T) {
	var out bytes.Buffer
	if err := ContactsListPane(nil, nil, models.ContactFilters{}, 123, "", nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("ContactsListPane.Render() error = %v", err)
	}

	html := out.String()
	expected := `id="contacts-count" class="inline-flex h-5 min-w-10 items-center justify-center rounded-md bg-muted px-2 text-xs font-medium text-muted-foreground shadow-[0_1px_2px_rgba(0,0,0,0.06)]">123</span>`
	if !strings.Contains(html, expected) {
		t.Fatalf("rendered contacts count does not reserve stable, theme-aware geometry: %s", html)
	}
}

func TestContactActivityLabelsDescribeProfileTimestamps(t *testing.T) {
	var out bytes.Buffer
	contact := models.Contact{CreatedAt: "Jan 2, 2025", UpdatedAt: "Mar 4, 2025"}
	if err := ContactReadOnlyActivityInfo(contact).Render(context.Background(), &out); err != nil {
		t.Fatalf("ContactReadOnlyActivityInfo.Render() error = %v", err)
	}
	html := out.String()
	for _, expected := range []string{"Added to Gofer", "Jan 2, 2025", "Contact updated", "Mar 4, 2025"} {
		if !strings.Contains(html, expected) {
			t.Fatalf("rendered activity section missing %q: %s", expected, html)
		}
	}
}

func TestContactReadOnlyViewLoadsRecentConversations(t *testing.T) {
	var out bytes.Buffer
	contact := models.Contact{ID: "contact-1", Name: "Jane", Email: "jane@example.com"}
	if err := ContactReadOnlyView(contact, nil, false, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("ContactReadOnlyView.Render() error = %v", err)
	}
	html := out.String()
	for _, expected := range []string{
		`data-contact-recent-activity-loading`,
		`hx-get="/contacts?contact=contact-1&amp;partial=activity"`,
		`>Recent activity<`,
		`Latest emails involving this contact.`,
		`>See all<`,
		`href="/?participant=jane%40example.com"`,
		`hx-get="/?participant=jane%40example.com"`,
		`data-sidebar-app-button="mail"`,
		`hx-select-oob="#sidebar-app-body:outerHTML,#sidebar-sync-controls:outerHTML,#mail-view:outerHTML,#app-pane-dialogs:outerHTML"`,
	} {
		if !strings.Contains(html, expected) {
			t.Fatalf("rendered contact view missing recent conversations marker %q: %s", expected, html)
		}
	}
}

func TestContactsDetailRendersGoferSyncHeaderAndFullWidthLocations(t *testing.T) {
	var out bytes.Buffer
	contact := models.Contact{
		ID:               "contact-1",
		Name:             "Jane",
		Email:            "jane@example.com",
		GoferSyncEnabled: true,
		SaveTargets:      []string{"local", "account:account-1"},
		SyncStatus:       "pending",
	}
	profile := models.ContactProfile{
		ID:          "contact-1",
		Origin:      "manual",
		SyncEnabled: true,
		Cards:       []models.ContactCard{{Kind: "local"}},
		SyncMemberships: []models.ContactSyncMembership{{
			AccountID: "account-1",
			Enabled:   true,
		}},
	}
	accounts := []models.Account{{ID: "account-1", Email: "jane.account@example.com"}}
	if err := ContactsDetail(&contact, &profile, false, false, accounts).Render(context.Background(), &out); err != nil {
		t.Fatalf("ContactsDetail.Render() error = %v", err)
	}
	html := out.String()
	for _, expected := range []string{
		`data-contact-detail-id="contact-1"`,
		`>Gofer Sync<`,
		`data-contact-sync-enabled-status`,
		`border-emerald-500/20`,
		`data-contact-sync-now`,
		`animate-spin`,
		`Sync now</button>`,
		`disabled`,
		`>Sync locations<`,
		`lg:col-span-2`,
		`>Local<`,
		`>jane.account@example.com<`,
		`data-contact-sync-operation-status`,
		`>Sync pending<`,
	} {
		if !strings.Contains(html, expected) {
			t.Fatalf("rendered Gofer Sync section missing %q: %s", expected, html)
		}
	}
}

func TestExistingContactRendersFocusedEditDialog(t *testing.T) {
	var out bytes.Buffer
	contact := models.Contact{ID: "contact-1", Name: "Jane Doe", Email: "jane@example.com"}
	profile := models.ContactProfile{ID: "contact-1", Origin: "observed", Cards: []models.ContactCard{{Kind: "local"}}}
	if err := ContactEditor(&contact, &profile, false, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("ContactEditor.Render() error = %v", err)
	}
	html := out.String()
	for _, expected := range []string{
		`data-contact-edit-trigger`,
		`id="contact-edit-contact-1"`,
		`data-contact-edit-form`,
		`action="/api/contacts?id=contact-1"`,
		`Save changes`,
		`How this contact was first created`,
		`>Observed<`,
		`>Sync locations<`,
		`name="sync_enabled"`,
		`data-contact-sync-enabled`,
		`data-contact-sync-targets`,
		`aria-disabled="true"`,
		`opacity-45`,
		`data-contact-avatar-editor`,
		`name="avatar_action"`,
		`data-contact-avatar-choose`,
		`title="Click to change profile picture"`,
	} {
		if !strings.Contains(html, expected) {
			t.Fatalf("rendered editor missing %q: %s", expected, html)
		}
	}
	// The contact lives in Gofer Local, so Local isn't one of the places
	// Gofer Sync could also copy it to.
	syncField := html[strings.Index(html, "data-contact-sync-targets"):]
	if end := strings.Index(syncField, `id="contact-edit-contact-1"`); end >= 0 {
		syncField = syncField[:end]
	}
	if strings.Contains(syncField, `data-templ-value="local"`) {
		t.Fatalf("the home is offered as a sync location: %s", syncField)
	}
	if strings.Contains(html, "Choose a JPEG, PNG, or WebP image") {
		t.Fatalf("editor should not render the old standalone avatar section: %s", html)
	}

	dialogStart := strings.Index(html, `id="contact-edit-contact-1"`)
	if dialogStart < 0 {
		t.Fatal("edit dialog not found")
	}
	if strings.Contains(html[dialogStart:], ">Activity<") {
		t.Fatalf("edit dialog should not contain activity section: %s", html[dialogStart:])
	}
}

func TestContactEditSyncSwitchEnablesTargetSelector(t *testing.T) {
	var out bytes.Buffer
	contact := models.Contact{ID: "contact-1", Name: "Jane Doe", Email: "jane@example.com", GoferSyncEnabled: true}
	profile := models.ContactProfile{ID: "contact-1", Origin: "manual", SyncEnabled: true}
	if err := ContactEditSyncPanel(&contact, &profile, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("ContactEditSyncPanel.Render() error = %v", err)
	}
	html := out.String()
	if !strings.Contains(html, `name="sync_enabled"`) || !strings.Contains(html, `checked`) {
		t.Fatalf("enabled sync switch was not checked: %s", html)
	}
	if !strings.Contains(html, `data-contact-sync-targets`) || !strings.Contains(html, `aria-disabled="false"`) {
		t.Fatalf("enabled target selector was not interactive: %s", html)
	}
}

func TestContactSyncSetupDialogRendersDiscoveryAndConflictSteps(t *testing.T) {
	contact := models.Contact{ID: "contact-1", Name: "Jane", Email: "jane@example.com"}
	var searching bytes.Buffer
	if err := ContactSyncSetupDialog(models.ContactSyncSetup{Contact: contact, Phase: "searching", SearchMode: "automatic"}).Render(context.Background(), &searching); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Searching sync locations", "email addresses, phone numbers, and names", `data-contact-sync-setup-auto-search="/api/contacts/contact-1/sync-setup/findings?mode=automatic"`} {
		if !strings.Contains(searching.String(), expected) {
			t.Fatalf("searching dialog missing %q: %s", expected, searching.String())
		}
	}

	var discovery bytes.Buffer
	setup := models.ContactSyncSetup{
		Contact: contact,
		Phase:   "discover",
		Locations: []models.ContactSyncSetupLocation{{
			AccountID:  "acc",
			Label:      "account@example.com",
			Provider:   "gmail",
			Candidates: []models.ContactSyncSetupCandidate{{Key: "gmail:people/1", Name: "Jane", Email: "jane@example.com", Phone: "+420 123 456 789", MatchEmail: true, MatchPhone: true, MatchName: true}},
		}},
	}
	if err := ContactSyncSetupDialog(setup).Render(context.Background(), &discovery); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Set up Gofer Sync", "1 possible match", "Search manually", "Search this account", `data-contact-sync-location-search-url="/api/contacts/contact-1/sync-setup/findings?mode=custom&amp;account_id=acc"`, "Recommended", "Email + phone + name match", "None of these contacts are the same person", `id="contact-sync-setup-selection-contact-1"`, `form="contact-sync-setup-selection-contact-1"`, "Review values"} {
		if !strings.Contains(discovery.String(), expected) {
			t.Fatalf("discovery dialog missing %q: %s", expected, discovery.String())
		}
	}
	if strings.Contains(discovery.String(), "How should Gofer search?") {
		t.Fatalf("discovery dialog still contains the global search controls: %s", discovery.String())
	}

	var resolve bytes.Buffer
	setup.Phase = "resolve"
	setup.ConflictFields = []models.ContactField{
		{ID: "local-name", Kind: "name", Value: "Jane", NormalizedValue: "jane", IsPrimary: true, Source: "manual"},
		{ID: "remote-name", Kind: "name", Value: "Jane Remote", NormalizedValue: "jane remote", Source: "synced:acc"},
		{ID: "local-phone", Kind: "phone", Value: "+420 123 456 789", NormalizedValue: "+420123456789", IsPrimary: true, Source: "manual"},
		{ID: "remote-phone", Kind: "phone", Value: "+54 9 11 3118-0670", NormalizedValue: "+5491131180670", Source: "synced:acc"},
	}
	if err := ContactSyncSetupDialog(setup).Render(context.Background(), &resolve); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Step 2 of 2", `name="preferred_name"`, "Jane Remote", "Choose the primary name", "other values stop being active there", "Choose the primary phone", "Every other number shown below remains an additional phone number", "Use selected values and sync"} {
		if !strings.Contains(resolve.String(), expected) {
			t.Fatalf("resolve dialog missing %q: %s", expected, resolve.String())
		}
	}
}

func TestContactResolverGroupsEqualValuesAcrossSources(t *testing.T) {
	fields := []models.ContactField{
		{ID: "local-primary", ProfileID: "contact-1", Kind: "phone", Label: "mobile", Value: "+54 9 11 3118-0670", NormalizedValue: "5491131180670", IsPrimary: true, Source: "manual"},
		{ID: "canonical-primary", ProfileID: "contact-1", Kind: "phone", Label: "mobile", Value: "+54 9 11 3118-0670", NormalizedValue: "5491131180670", IsPrimary: true, Source: "canonical"},
		{ID: "gmail-primary", ProfileID: "contact-1", Kind: "phone", Label: "mobile", Value: "+54 9 11 3118-0670", NormalizedValue: "5491131180670", IsPrimary: true, Source: "synced:gmail"},
		{ID: "local-alternative", ProfileID: "contact-1", Kind: "phone", Label: "mobile", Value: "+420703979854", NormalizedValue: "420703979854", Source: "manual"},
		{ID: "canonical-alternative", ProfileID: "contact-1", Kind: "phone", Label: "mobile", Value: "+420703979854", NormalizedValue: "420703979854", Source: "canonical"},
		{ID: "gmail-alternative", ProfileID: "contact-1", Kind: "phone", Label: "work", Value: "+420703979854", NormalizedValue: "420703979854", Source: "synced:gmail"},
	}
	groups := contactResolverValueGroups(fields, "phone")
	if len(groups) != 2 {
		t.Fatalf("resolver groups = %#v, want two distinct phone values", groups)
	}
	if !groups[0].IsPrimary || len(groups[0].Sources) != 3 {
		t.Fatalf("primary group = %#v, want one bootstrap value with three stored sources", groups[0])
	}
	if len(groups[1].Labels) != 2 || len(groups[1].Sources) != 3 {
		t.Fatalf("alternative group = %#v, want combined labels and sources", groups[1])
	}
	if !groups[0].IsCanonicalPrimary || groups[1].IsCanonicalPrimary {
		t.Fatalf("canonical primary flags = %#v, want only the first number marked current primary", groups)
	}

	checked := 0
	for index := range groups {
		if contactResolverValueGroupChecked(groups, index) {
			checked++
		}
	}
	if checked != 1 {
		t.Fatalf("checked resolver groups = %d, want exactly one bootstrap value", checked)
	}

	locations := []models.ContactSyncSetupLocation{{AccountID: "gmail", Label: "account@example.com", Provider: "gmail"}}
	locationLabels := contactSyncSetupLocationLabels(context.Background(), groups[0].Sources, locations)
	if !reflect.DeepEqual(locationLabels, []string{"Local", "account@example.com"}) {
		t.Fatalf("visible sync locations = %#v, want local and provider without canonical", locationLabels)
	}
	if got := contactSyncSetupSourceDisplay(context.Background(), "canonical", locations); got != "" {
		t.Fatalf("canonical display = %q, want hidden internal source", got)
	}

	var out bytes.Buffer
	setup := models.ContactSyncSetup{Contact: models.Contact{ID: "contact-1"}, ConflictFields: fields, Locations: locations}
	if err := ContactSyncSetupResolve(setup).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, expected := range []string{"+54 9 11 3118-0670", "Current primary", "Found in 2 locations", "account@example.com"} {
		if !strings.Contains(html, expected) {
			t.Fatalf("sync resolver missing %q: %s", expected, html)
		}
	}
	if strings.Contains(html, ">Canonical<") {
		t.Fatalf("sync resolver exposed internal canonical source: %s", html)
	}
	if count := strings.Count(html, "Current primary"); count != 1 {
		t.Fatalf("current primary markers = %d, want exactly one: %s", count, html)
	}
}

func TestContactAvatarPreviewURLRequestsLargerGooglePhoto(t *testing.T) {
	got, ok := GoogleAvatarLargeURL("https://lh3.googleusercontent.com/-abc/s100/photo.jpg?sz=50")
	if !ok || !strings.Contains(got, "/s1024/photo.jpg") || !strings.Contains(got, "sz=1024") {
		t.Fatalf("large URL = %q, want Google size override", got)
	}

	got, ok = GoogleAvatarLargeURL("https://lh3.googleusercontent.com/a-/ALV-UjV=s96-c")
	if !ok || !strings.Contains(got, "=s1024-c") || !strings.Contains(got, "sz=1024") {
		t.Fatalf("large URL = %q, want Google path size override", got)
	}

	// The preview asks Gofer for the large version of the saved photo, since
	// Gofer only fetches photos saved for a contact.
	saved := "https://lh3.googleusercontent.com/a-/ALV-UjV=s96-c"
	if got := contactAvatarPreviewURL(saved); got != "/api/provider-avatar?url="+url.QueryEscape(saved)+"&size=large" {
		t.Fatalf("preview URL = %q", got)
	}

	dataURL := "data:image/png;base64,abc"
	if got := contactAvatarPreviewURL(dataURL); got != dataURL {
		t.Fatalf("data URL = %q, want unchanged", got)
	}

	otherURL := "https://photos.example/jane.jpg?sz=50"
	if got := contactAvatarPreviewURL(otherURL); got != otherURL {
		t.Fatalf("non-Google URL = %q, want unchanged", got)
	}
}

// The browser never gets the web address of a contact's photo to load, not
// even one that Gofer can't read.
func TestContactAvatarRenderURLLoadsWebPhotosThroughGofer(t *testing.T) {
	for _, raw := range []string{
		"https://lh3.googleusercontent.com/a-/ALV-UjV=s100",
		"https://photos.example/jane.jpg?size=50&v=2",
		"http://photos.example/jane.jpg",
		"HTTPS://photos.example/jane.jpg",
		"https://photos.example/100%.jpg",
	} {
		if got, want := ContactAvatarRenderURL(raw), "/api/provider-avatar?url="+url.QueryEscape(raw); got != want {
			t.Errorf("render URL = %q, want %q", got, want)
		}
	}

	for _, raw := range []string{
		"",
		"/api/avatars/hash",
		"data:image/png;base64,abc",
	} {
		if got := ContactAvatarRenderURL(raw); got != raw {
			t.Fatalf("render URL = %q, want %q unchanged", got, raw)
		}
	}
}

// Photos that came inside a vCard are stored as data: addresses, and the
// avatar has to show them, not a blocked address.
func TestContactAvatarShowsInlinePhotos(t *testing.T) {
	photo := "data:image/png;base64,cGhvdG8="
	contact := models.Contact{ID: "contact-1", Name: "Alex Rivera", Email: "alex@example.com", AvatarURL: photo}
	var out bytes.Buffer
	if err := ContactAvatar(contact, "size-10", "").Render(context.Background(), &out); err != nil {
		t.Fatalf("ContactAvatar.Render() error = %v", err)
	}
	if want := `src="` + photo + `"`; !strings.Contains(out.String(), want) {
		t.Fatalf("avatar lacks %s: %s", want, out.String())
	}
}
