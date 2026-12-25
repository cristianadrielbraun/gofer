package views

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func renderForPause(t *testing.T, component interface {
	Render(context.Context, io.Writer) error
}) string {
	t.Helper()
	var out strings.Builder
	if err := component.Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// The account's menu offers to pause its sync, or to resume it while it is
// paused, and the card says that it is. Local folders have nothing to pause.
func TestAccountMenuPausesAndResumesSync(t *testing.T) {
	for _, provider := range []string{"imap", "gmail", "outlook", "jmap", "dav", "local"} {
		for _, paused := range []bool{false, true} {
			account := models.Account{ID: "acct-1", Provider: provider, Name: "Work", Email: "work@example.com", EmailSyncEnabled: provider != "dav", SyncPaused: paused}
			html := renderForPause(t, SettingsAccountCard(account))
			if provider == "local" {
				if strings.Contains(html, "data-account-pause-sync") {
					t.Fatal("Local folders can be paused")
				}
				continue
			}
			label, other, asks := "Pause sync", "Resume sync", `{&#34;paused&#34;:&#34;true&#34;}`
			if paused {
				label, other, asks = "Resume sync", "Pause sync", `{&#34;paused&#34;:&#34;false&#34;}`
			}
			for _, want := range []string{`data-account-pause-sync="acct-1"`, `hx-post="/api/accounts/acct-1/sync-paused"`, `hx-target="#account-card-acct-1"`, label, asks} {
				if !strings.Contains(html, want) {
					t.Fatalf("%s, paused %t: the card lacks %q", provider, paused, want)
				}
			}
			if strings.Contains(html, other) || strings.Contains(html, "Sync is paused") != paused || strings.Contains(html, `data-account-sync-paused="acct-1"`) != paused {
				t.Fatalf("%s, paused %t: the card shows the wrong state", provider, paused)
			}
		}
	}
	deleting := models.Account{ID: "acct-1", Provider: "imap", SyncPaused: true, IsDeleting: true}
	if html := renderForPause(t, SettingsAccountCard(deleting)); strings.Contains(html, "Sync is paused") {
		t.Fatal("an account being deleted says that it is paused")
	}
}

// The sidebars of Mail, Contacts and Calendar mark a paused account, and no
// other, with an icon that has a name.
func TestSidebarsMarkPausedAccounts(t *testing.T) {
	for _, paused := range []bool{false, true} {
		account := models.Account{ID: "acct-1", Provider: "gmail", Name: "Work", Email: "work@example.com", EmailSyncEnabled: true, ContactSyncEnabled: true, CalendarSyncEnabled: true,
			CalendarSources: []models.AccountCalendarSource{{ID: "cal-1", Name: "Meetings"}}, SyncPaused: paused}
		for name, html := range map[string]string{
			"Mail":     renderForPause(t, SidebarAccountSection(account, "", nil, models.EmailFilters{})),
			"Contacts": renderForPause(t, ContactsSidebarAccountSection(account, models.ContactFilters{}, nil)),
			"Calendar": renderForPause(t, CalendarSidebarContent([]models.Account{account}, false)),
		} {
			if strings.Contains(html, `data-account-sync-paused="acct-1"`) != paused || strings.Contains(html, `aria-label="Sync is paused"`) != paused {
				t.Fatalf("%s sidebar, paused %t: %s", name, paused, html)
			}
			if strings.Contains(html, "menu button takes its place") {
				t.Fatalf("%s sidebar shows a code comment", name)
			}
		}
	}
}

// The Sync tab says that the account is paused, instead of testing Outlook
// notifications it doesn't get.
func TestSyncTabSaysTheAccountIsPaused(t *testing.T) {
	for _, paused := range []bool{false, true} {
		push := models.OutlookPushSettings{AccountID: "out", Enabled: true, Available: true, Paused: paused}
		html := renderForPause(t, SettingsSyncTab(models.SyncSettings{SyncIntervalMinutes: 5, Accounts: []models.AccountSyncStatus{
			{AccountID: "out", AccountName: "Work", Provider: "outlook", OutlookPush: &push, Paused: paused},
		}}, nil, nil))
		if strings.Contains(html, `data-account-sync-paused="out"`) != paused || strings.Contains(html, "Sync is paused") != paused {
			t.Fatalf("paused %t: the account's card says otherwise", paused)
		}
		if strings.Contains(html, "data-outlook-push-services") == paused {
			t.Fatalf("paused %t: the state of the notifications shows %t", paused, !paused)
		}
	}
}

// The progress of the mail kept on the server says why it stands still, and
// offers no download, which would wait too.
func TestKeepContentProgressWhilePaused(t *testing.T) {
	for _, paused := range []bool{false, true} {
		data := KeepContentData{AccountID: "acct-1", Level: models.KeepContentAll, MaxLevel: models.KeepContentAll, MaxBytes: 25 << 20, OverLimit: true, Paused: paused,
			Progress: storage.KeptContentProgress{Kept: 10, Wanted: 20, TooBig: 2, Failed: 1}}
		html := renderForPause(t, KeepContentProgress(data))
		if strings.Contains(strings.ToLower(html), "sync is paused") != paused {
			t.Fatalf("paused %t: %s", paused, html)
		}
		for _, offer := range []string{"keep-content/over-limit", "keep-content/retry"} {
			if strings.Contains(html, offer) == paused {
				t.Fatalf("paused %t: %s offered %t", paused, offer, !paused)
			}
		}
	}
	done := KeepContentData{AccountID: "acct-1", Level: models.KeepContentAll, MaxLevel: models.KeepContentAll, Paused: true, Progress: storage.KeptContentProgress{Kept: 20, Wanted: 20}}
	if html := renderForPause(t, KeepContentProgress(done)); strings.Contains(strings.ToLower(html), "sync is paused") {
		t.Fatal("everything is kept already, and the progress still waits")
	}
}

// With only paused calendars their old state isn't shown as a fresh sync.
func TestCalendarStateWhilePaused(t *testing.T) {
	last := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	month := CalendarMonthData{HasSources: true, LastSyncedAt: &last}
	if got := calendarSyncMessage(t.Context(), month); got == "Sync is paused" || !strings.Contains(calendarAgendaStatusDotClass(month), "emerald") {
		t.Fatalf("not paused: %q", got)
	}
	month.SyncPaused = true
	if got := calendarSyncMessage(t.Context(), month); got != "Sync is paused" {
		t.Fatalf("paused: %q", got)
	}
	if strings.Contains(calendarAgendaStatusDotClass(month), "emerald") || strings.Contains(calendarSyncMessageClass(month), "emerald") {
		t.Fatal("a paused sync shows as up to date")
	}
	month.Syncing = true
	if got := calendarSyncMessage(t.Context(), month); got == "Sync is paused" {
		t.Fatal("a refresh by hand doesn't show")
	}
}
