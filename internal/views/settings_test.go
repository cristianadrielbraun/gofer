package views

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/themebuilder"
)

func TestSettingsSyncTabIncludesUnifiedFoldersPanel(t *testing.T) {
	var out bytes.Buffer
	if err := SettingsSyncTab(models.SyncSettings{SyncIntervalMinutes: 5}, nil, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsSyncTab.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		"Sync settings",
		"Unified folders",
		`name="unified_folders_enabled"`,
		`name="unified_folder_inbox_enabled"`,
		`name="unified_folder_starred_enabled"`,
		`name="unified_folder_spam_enabled"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered sync tab missing %q: %s", want, html)
		}
	}
	if strings.Contains(html, "Spam and junk folders across accounts.") {
		t.Fatalf("unified folder rows should not render descriptions: %s", html)
	}
	if strings.Contains(html, `name="unified_folder_scheduled_enabled"`) {
		t.Fatalf("scheduled should not render as a unified folder setting: %s", html)
	}
}

func TestSettingsAdvancedTabIncludesEmailLinkRegistration(t *testing.T) {
	var out bytes.Buffer
	if err := SettingsAdvancedTab(nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsAdvancedTab.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		"Email links",
		`data-mailto-handler-button`,
		`data-mailto-handler-test-button`,
		`data-mailto-handler-status`,
		"Test email link",
		"Use Gofer",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered advanced settings missing %q: %s", want, html)
		}
	}
}

func TestSettingsAccountCardKeepsPrimaryActionsVisibleAndMovesSecondaryActionsToMenu(t *testing.T) {
	tests := []struct {
		name             string
		account          models.Account
		secondaryActions []string
	}{
		{
			name: "gmail",
			account: models.Account{
				ID:               "acc-gmail",
				Name:             "Personal Gmail",
				Email:            "person@gmail.com",
				Provider:         "gmail",
				EmailSyncEnabled: true,
			},
			secondaryActions: []string{"reconnect", "repair", "delete"},
		},
		{
			name: "outlook",
			account: models.Account{
				ID:       "acc-outlook",
				Name:     "Work Outlook",
				Email:    "person@outlook.com",
				Provider: "outlook",
			},
			secondaryActions: []string{"reconnect", "delete"},
		},
		{
			name: "imap",
			account: models.Account{
				ID:       "acc-imap",
				Name:     "Other mail",
				Email:    "person@example.com",
				Provider: "imap",
			},
			secondaryActions: []string{"delete"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := SettingsAccountCard(tt.account).Render(context.Background(), &out); err != nil {
				t.Fatalf("SettingsAccountCard.Render() error = %v", err)
			}
			html := out.String()
			for _, want := range []string{
				`data-account-primary-action="edit"`,
				`data-account-primary-action="test"`,
				`id="account-actions-menu-` + tt.account.ID + `"`,
				`aria-label="More actions for ` + tt.account.Name + `"`,
				`data-account-actions-menu="` + tt.account.ID + `"`,
				`id="test-account-` + tt.account.ID + `"`,
				`data-account-test-dialog-open`,
				`hx-post="/api/accounts/` + tt.account.ID + `/test"`,
				`hx-swap="none"`,
				`data-account-test-service`,
				`data-account-test-icon="testing"`,
				`data-account-test-icon="success"`,
				`data-account-test-retry`,
				`data-account-test-identity`,
				tt.account.Name,
				tt.account.Email,
				"Test Account Connection",
				"Test Again",
				"Account actions",
			} {
				if !strings.Contains(html, want) {
					t.Errorf("account card missing %q", want)
				}
			}
			if got := strings.Count(html, `data-account-primary-action=`); got != 2 {
				t.Errorf("primary action count = %d, want 2", got)
			}
			if got := strings.Count(html, `account-action-btn`); got != 2 {
				t.Errorf("account action style count = %d, want 2", got)
			}
			if strings.Contains(html, `data-test-btn`) {
				t.Errorf("account card should not render the removed inline test-button animation hook")
			}
			if strings.Contains(html, `data-account-test-summary`) {
				t.Errorf("account test dialog should render only provider service cards: %s", html)
			}
			if strings.Contains(html, "Gofer will check the configured mail services") {
				t.Errorf("account test dialog should not render the removed subtitle: %s", html)
			}
			switch tt.account.Provider {
			case "gmail":
				if got := strings.Count(html, `data-account-test-service=`); got != 1 {
					t.Errorf("Gmail account test service count = %d, want 1", got)
				}
				if !strings.Contains(html, `data-account-test-service="gmail"`) || !strings.Contains(html, "Gmail API") {
					t.Errorf("Gmail account card should render the Gmail API test section: %s", html)
				}
				if strings.Contains(html, `data-account-test-service="imap"`) || strings.Contains(html, `data-account-test-service="smtp"`) {
					t.Errorf("Gmail account card should not render IMAP/SMTP test sections: %s", html)
				}
			case "outlook":
				if got := strings.Count(html, `data-account-test-service=`); got != 1 {
					t.Errorf("Outlook account test service count = %d, want 1", got)
				}
				if !strings.Contains(html, `data-account-test-service="graph"`) {
					t.Errorf("Outlook account card should render the Graph test section: %s", html)
				}
				if strings.Contains(html, `data-account-test-service="imap"`) || strings.Contains(html, `data-account-test-service="smtp"`) {
					t.Errorf("Outlook account card should not render IMAP/SMTP test sections: %s", html)
				}
			default:
				if got := strings.Count(html, `data-account-test-service=`); got != 2 {
					t.Errorf("account test service count = %d, want 2", got)
				}
				for _, service := range []string{"imap", "smtp"} {
					if !strings.Contains(html, `data-account-test-service="`+service+`"`) {
						t.Errorf("account card missing %s test section: %s", service, html)
					}
				}
			}
			for _, action := range tt.secondaryActions {
				if !strings.Contains(html, `data-account-secondary-action="`+action+`"`) {
					t.Errorf("account actions menu missing %q", action)
				}
			}
			if got := strings.Count(html, `data-account-secondary-action=`); got != len(tt.secondaryActions) {
				t.Errorf("secondary action count = %d, want %d", got, len(tt.secondaryActions))
			}
		})
	}
}

func TestSettingsAccountCardShowsCurrentMailSyncError(t *testing.T) {
	account := models.Account{
		ID:               "acc-error",
		Name:             "Work account",
		Email:            "person@example.com",
		Provider:         "imap",
		EmailSyncEnabled: true,
		EmailSyncError:   "authentication failed",
		EmailSyncErrorAt: "2026-07-16T08:30:00Z",
	}

	var out bytes.Buffer
	if err := SettingsAccountCard(account).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsAccountCard.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		`data-settings-account-sync-error="acc-error"`,
		"Mail sync failed",
		`aria-label="Show mail sync error for Work account"`,
		`data-slot="popover-trigger"`,
		`data-templ-side="bottom" data-templ-align="start"`,
		`data-settings-account-sync-error-message`,
		"authentication failed",
		`data-account-sync-error-at="2026-07-16T08:30:00Z"`,
		"Last failure:",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("account card sync error missing %q: %s", want, html)
		}
	}

	marker := `data-settings-account-sync-error="acc-error"`
	start := strings.Index(html, marker)
	if start == -1 {
		t.Fatalf("account card sync error markup not found: %s", html)
	}
	end := strings.Index(html[start:], `data-slot="popover-trigger"`)
	if end == -1 {
		t.Fatalf("account card sync error popover not found: %s", html)
	}
	if strings.Contains(html[start:start+end], " hidden") {
		t.Fatalf("current account sync error should be visible: %s", html[start:start+end])
	}
}

func TestSettingsAccountCardHidesMailSyncErrorWithoutCurrentIssue(t *testing.T) {
	account := models.Account{
		ID:               "acc-healthy",
		Name:             "Healthy account",
		Email:            "healthy@example.com",
		Provider:         "imap",
		EmailSyncEnabled: true,
	}

	var out bytes.Buffer
	if err := SettingsAccountCard(account).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsAccountCard.Render() error = %v", err)
	}
	html := out.String()
	marker := `data-settings-account-sync-error="acc-healthy"`
	start := strings.Index(html, marker)
	if start == -1 {
		t.Fatalf("account card sync error live region not found: %s", html)
	}
	end := strings.Index(html[start:], `data-slot="popover-trigger"`)
	if end == -1 {
		t.Fatalf("account card sync error popover region not found: %s", html)
	}
	if !strings.Contains(html[start:start+end], " hidden") {
		t.Fatalf("healthy account sync error should be hidden: %s", html[start:start+end])
	}
}

func TestSettingsSyncTabRendersUnifiedFolderAccountSwitches(t *testing.T) {
	settings := models.SyncSettings{
		SyncIntervalMinutes: 5,
		Accounts: []models.AccountSyncStatus{
			{AccountID: "acc-a", AccountName: "Primary", AccountEmail: "primary@example.com", Color: "#d2802d"},
			{AccountID: "acc-b", AccountName: "Archive", AccountEmail: "archive@example.com", Color: "#4f8f6b"},
		},
	}
	settings.UnifiedAccounts = settings.Accounts
	uiSettings := map[string]string{
		"unified_folder_inbox_account_acc-b_enabled": "false",
	}

	var out bytes.Buffer
	if err := SettingsSyncTab(settings, uiSettings, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsSyncTab.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		`aria-label="Choose accounts for Inbox"`,
		`name="unified_folder_inbox_account_acc-a_enabled"`,
		`name="unified_folder_inbox_account_acc-b_enabled"`,
		`data-unified-folder-account-switch="inbox"`,
		"primary@example.com",
		"archive@example.com",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered unified folder account controls missing %q: %s", want, html)
		}
	}
	if strings.Contains(html, `name="unified_folder_scheduled_account_acc-a_enabled"`) {
		t.Fatalf("scheduled should not render account-level unified settings: %s", html)
	}
}

func TestSettingsSyncTabRendersFolderRemotePaths(t *testing.T) {
	settings := models.SyncSettings{
		SyncIntervalMinutes: 1,
		Accounts: []models.AccountSyncStatus{
			{
				AccountID:    "acc-gmail",
				AccountName:  "Gmail",
				AccountEmail: "user@gmail.com",
				Folders: []models.FolderSyncStatus{
					{ID: "acc_gmail_sent", Name: "sent", RemoteID: "[Gmail]/Sent Mail", Role: "sent", Icon: "send", IsIDLE: true},
					{ID: "acc_sent", Name: "sent", RemoteID: "Sent", Role: "sent", Icon: "send", IsIDLE: false},
					{ID: "acc_deep", Name: "Trash/Two/Nested/Three", FolderName: "Three", RemoteID: "Trash/Two/Nested/Three", Icon: "folder"},
				},
			},
		},
	}

	var out bytes.Buffer
	if err := SettingsSyncTab(settings, nil, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsSyncTab.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		`data-folder-id="acc_gmail_sent"`,
		"[Gmail]/Sent Mail",
		// A deep folder shows its top folder and own name, and its tooltip
		// the whole path.
		">Trash/…/Three</span>",
		`data-slot="tooltip-trigger"`,
		"Trash/Two/Nested/Three",
		`data-folder-id="acc_sent"`,
		">Sent</span>",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered sync folder paths missing %q: %s", want, html)
		}
	}
	if strings.Contains(html, ">sent ") {
		t.Fatalf("rendered sync folder should prefer remote path over role/name label: %s", html)
	}
}

func TestSettingsSyncTabShowsConfiguredIDLEFolderInPollingDuringFallback(t *testing.T) {
	settings := models.SyncSettings{
		SyncIntervalMinutes: 5,
		Accounts: []models.AccountSyncStatus{{
			AccountID:    "acc-imap",
			AccountName:  "IMAP",
			AccountEmail: "user@example.com",
			Provider:     "imap",
			Folders: []models.FolderSyncStatus{{
				ID:                 "acc_inbox",
				Name:               "INBOX",
				RemoteID:           "INBOX",
				Role:               "inbox",
				Icon:               "inbox",
				IsIDLE:             true,
				EffectiveIDLE:      false,
				IDLEFallbackReason: "the server does not advertise IMAP IDLE",
			}},
		}},
	}

	var out bytes.Buffer
	if err := SettingsSyncTab(settings, nil, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsSyncTab.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		`data-poll-zone="acc-imap"`,
		`data-folder-id="acc_inbox"`,
		`data-configured-idle="true"`,
		`data-effective-idle="false"`,
		`data-idle-fallback-warning`,
		`aria-label="Show IDLE fallback reason"`,
		"INBOX was moved to polling because the server does not advertise IMAP IDLE.",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered fallback folder missing %q: %s", want, html)
		}
	}
	if strings.Index(html, `data-folder-id="acc_inbox"`) < strings.Index(html, `data-poll-zone="acc-imap"`) {
		t.Fatalf("fallback folder rendered outside polling zone: %s", html)
	}
}

func TestSyncFolderPillHidesWarningWithoutFallbackReason(t *testing.T) {
	var out bytes.Buffer
	folder := models.FolderSyncStatus{
		ID:            "acc_inbox",
		Name:          "INBOX",
		RemoteID:      "INBOX",
		Role:          "inbox",
		Icon:          "inbox",
		IsIDLE:        true,
		EffectiveIDLE: true,
	}
	if err := syncFolderPill(folder, 5, "acc-imap").Render(context.Background(), &out); err != nil {
		t.Fatalf("syncFolderPill.Render() error = %v", err)
	}
	html := out.String()
	marker := `data-idle-fallback-warning class="`
	start := strings.Index(html, marker)
	if start == -1 {
		t.Fatalf("rendered pill missing fallback warning wrapper: %s", html)
	}
	start += len(marker)
	end := strings.Index(html[start:], `"`)
	if end == -1 {
		t.Fatalf("rendered pill has malformed fallback warning class: %s", html)
	}
	classes := strings.Fields(html[start : start+end])
	if !slices.Contains(classes, "hidden") || slices.Contains(classes, "inline-flex") {
		t.Fatalf("healthy pill warning classes = %q, want hidden without inline-flex", classes)
	}
}

func TestIdleFallbackTooltipIncludesTemporaryRetry(t *testing.T) {
	text := idleFallbackTooltip(context.Background(), models.FolderSyncStatus{
		Name:               "INBOX",
		RemoteID:           "INBOX",
		IDLEFallbackReason: "the IDLE connection was closed",
		IDLERetryAt:        time.Now().Add(2 * time.Minute).UTC().Format(time.RFC3339),
	})
	if !strings.Contains(text, "INBOX was moved to polling because the IDLE connection was closed.") || !strings.Contains(text, "Gofer will try again in") {
		t.Fatalf("idleFallbackTooltip() = %q", text)
	}
	spanish := idleFallbackTooltip(i18n.WithLocale(context.Background(), "es"), models.FolderSyncStatus{
		Name:               "INBOX",
		RemoteID:           "INBOX",
		IDLEFallbackReason: "the IDLE connection was closed",
	})
	if spanish != "INBOX pasó a consulta periódica porque se cerró la conexión IDLE." {
		t.Fatalf("Spanish idleFallbackTooltip() = %q", spanish)
	}
}

func TestSettingsSyncTabRendersGmailFolderModes(t *testing.T) {
	settings := models.SyncSettings{
		SyncIntervalMinutes: 5,
		Accounts: []models.AccountSyncStatus{
			{
				AccountID:    "acc-gmail",
				AccountName:  "Gmail",
				AccountEmail: "user@gmail.com",
				Provider:     "gmail",
				Folders: []models.FolderSyncStatus{
					{ID: "acc_gmail_inbox", Name: "INBOX", RemoteID: "INBOX", Role: "inbox", Icon: "inbox", IsIDLE: true},
				},
			},
		},
	}

	var out bytes.Buffer
	if err := SettingsSyncTab(settings, nil, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsSyncTab.Render() error = %v", err)
	}
	html := out.String()
	// Gmail accounts choose their real-time folders the same way IMAP accounts
	// do, so they get the same folder grid and no separate API card.
	for _, want := range []string{
		`data-idle-zone="acc-gmail"`,
		`data-poll-zone="acc-gmail"`,
		`data-folder-id="acc_gmail_inbox"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered Gmail sync card missing %q: %s", want, html)
		}
	}
	for _, notWant := range []string{
		"Gmail API sync",
		"Gmail sync uses Gmail API history changes instead of per-folder IMAP IDLE.",
	} {
		if strings.Contains(html, notWant) {
			t.Fatalf("Gmail sync card should not render the old API card %q: %s", notWant, html)
		}
	}
}

// An Outlook account chooses its IMAP IDLE folders in the same grid as other
// accounts, inside its IMAP IDLE option. Its Reconnect button's form sits
// after the sync form, since a form can't hold another.
func TestSettingsSyncTabRendersOutlookFoldersInTheIDLEOption(t *testing.T) {
	settings := models.SyncSettings{
		SyncIntervalMinutes: 5,
		Accounts: []models.AccountSyncStatus{
			{
				AccountID:    "acc-outlook",
				AccountName:  "Work",
				AccountEmail: "alex@example.com",
				Provider:     "outlook",
				Folders: []models.FolderSyncStatus{
					{ID: "acc_outlook_inbox", Name: "Inbox", RemoteID: "Inbox", Role: "inbox", Icon: "inbox", IsIDLE: true},
				},
				OutlookPush: &models.OutlookPushSettings{AccountID: "acc-outlook", Enabled: true},
			},
		},
	}

	var out bytes.Buffer
	if err := SettingsSyncTab(settings, nil, nil).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsSyncTab.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		`data-idle-zone="acc-outlook"`,
		`data-poll-zone="acc-outlook"`,
		`data-folder-id="acc_outlook_inbox"`,
		"IMAP IDLE",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered Outlook sync card missing %q: %s", want, html)
		}
	}
	if strings.Contains(html, "Outlook Graph sync") {
		t.Fatalf("Outlook sync card still renders the old API card: %s", html)
	}
	formStart := strings.Index(html, `id="sync-settings-form"`)
	formEnd := formStart + strings.Index(html[formStart:], "</form>")
	reauth := strings.Index(html, `id="outlook-reauth-acc-outlook"`)
	if formStart < 0 || reauth < formEnd {
		t.Fatalf("the Reconnect form is missing or inside the sync form: %s", html)
	}
	for _, want := range []string{`name="email_address" value="alex@example.com"`, `name="display_name" value="Work"`, `name="flow_action" value="reconnect"`} {
		if !strings.Contains(html[reauth:], want) {
			t.Fatalf("the Reconnect form is missing %q: %s", want, html[reauth:])
		}
	}
}

func TestEditAccountDialogRendersOutlookGraphMailPanels(t *testing.T) {
	data := models.EditAccountData{
		AccountID:    "acc-outlook",
		Provider:     "outlook",
		EmailAddress: "user@outlook.com",
		DisplayName:  "Outlook",
	}

	var out bytes.Buffer
	if err := EditAccountDialog(data).Render(context.Background(), &out); err != nil {
		t.Fatalf("EditAccountDialog.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		`name="provider" value="outlook"`,
		"Microsoft Graph",
		"Outlook mail is read through Microsoft Graph delta sync, and messages and drafts are sent through Microsoft Graph.",
		"data-wizard-skip-sending",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered Outlook edit dialog missing %q: %s", want, html)
		}
	}
	for _, notWant := range []string{
		`name="imap_host"`,
		`name="smtp_host"`,
		"IMAP Host",
		"SMTP Host",
		"(IMAP)",
		"(SMTP)",
		"Outlook Sending",
		`data-account-wizard-step="2"`,
	} {
		if strings.Contains(html, notWant) {
			t.Fatalf("Outlook edit dialog should not render mail transport field %q: %s", notWant, html)
		}
	}
}

func TestAccountDialogsOfferOnlyExplicitMailTransportModes(t *testing.T) {
	var addOut bytes.Buffer
	if err := AddAccountDialog().Render(context.Background(), &addOut); err != nil {
		t.Fatalf("AddAccountDialog.Render() error = %v", err)
	}
	var editOut bytes.Buffer
	if err := EditAccountDialog(models.EditAccountData{
		AccountID:    "acc-imap",
		Provider:     "imap",
		EmailAddress: "user@example.com",
		IMAPTLSMode:  "tls",
		SMTPTLSMode:  "starttls",
	}).Render(context.Background(), &editOut); err != nil {
		t.Fatalf("EditAccountDialog.Render() error = %v", err)
	}

	for name, html := range map[string]string{"add": addOut.String(), "edit": editOut.String()} {
		if strings.Contains(html, `value="none"`) {
			t.Fatalf("%s account dialog still offers an unencrypted mail transport: %s", name, html)
		}
		for _, want := range []string{`value="tls"`, `value="starttls"`, `value="plaintext"`, "admin exception"} {
			if !strings.Contains(html, want) {
				t.Fatalf("%s account dialog missing transport option %q: %s", name, want, html)
			}
		}
	}
}

func TestAccountDialogsIncludeCalendarServiceSection(t *testing.T) {
	var addOut bytes.Buffer
	if err := AddAccountDialog().Render(context.Background(), &addOut); err != nil {
		t.Fatalf("AddAccountDialog.Render() error = %v", err)
	}
	addCalendarButton := renderedWizardButtonForStep(addOut.String(), `data-account-wizard-target-step="5"`)
	if addCalendarButton == "" {
		t.Fatalf("add account dialog did not render a Calendar navigation button")
	}
	// Contacts and calendar both wait for the mail account, and both start off.
	if !strings.Contains(addCalendarButton, " disabled") {
		t.Fatalf("add account Calendar navigation button must wait for the mail account: %s", addCalendarButton)
	}
	if addContactsButton := renderedWizardButtonForStep(addOut.String(), `data-account-wizard-target-step="4"`); !strings.Contains(addContactsButton, " disabled") {
		t.Fatalf("add account Contacts navigation button must wait for the mail account: %s", addContactsButton)
	}
	for _, service := range []string{"contacts", "calendar"} {
		if !strings.Contains(addOut.String(), `data-wizard-service-initial-enabled="false" data-wizard-service-switch="`+service+`"`) &&
			!strings.Contains(addOut.String(), `data-wizard-service-switch="`+service+`" data-wizard-service-initial-enabled="false"`) {
			t.Fatalf("add account %s switch must start off", service)
		}
	}
	for _, want := range []string{
		"Calendar",
		"Meetings and events",
		`data-wizard-service-switch="calendar"`,
		`data-wizard-step="4"`,
		`data-wizard-step="5"`,
		`add-contacts-content`,
		`add-calendar-content`,
	} {
		if !strings.Contains(addOut.String(), want) {
			t.Fatalf("add account dialog missing Calendar service marker %q: %s", want, addOut.String())
		}
	}

	var postCreateOut bytes.Buffer
	if err := AddAccountPostCreateStep(models.EditAccountData{AccountID: "created-account"}).Render(context.Background(), &postCreateOut); err != nil {
		t.Fatalf("AddAccountPostCreateStep.Render() error = %v", err)
	}
	for _, want := range []string{`add-wizard-footer-step-4`, `add-wizard-footer-step-5`, `add-calendar-content`, "Contact sync", "Calendar sync"} {
		if !strings.Contains(postCreateOut.String(), want) {
			t.Fatalf("post-create account wizard missing separate Calendar marker %q: %s", want, postCreateOut.String())
		}
	}

	var editOut bytes.Buffer
	if err := EditAccountDialog(models.EditAccountData{
		AccountID:    "calendar-account",
		Provider:     "outlook",
		EmailAddress: "calendar@outlook.com",
	}).Render(context.Background(), &editOut); err != nil {
		t.Fatalf("EditAccountDialog.Render() error = %v", err)
	}
	editCalendarButton := renderedWizardButtonForStep(editOut.String(), `data-account-wizard-target-step="4"`)
	if editCalendarButton == "" {
		t.Fatalf("edit account dialog did not render a Calendar navigation button")
	}
	if strings.Contains(editCalendarButton, " disabled") {
		t.Fatalf("edit account Calendar navigation button must remain selectable: %s", editCalendarButton)
	}
	editCalendarSwitch := renderedWizardSwitchForService(editOut.String(), "calendar")
	if editCalendarSwitch == "" {
		t.Fatalf("edit account dialog did not render a Calendar switch")
	}
	if strings.Contains(editCalendarSwitch, "disabled") {
		t.Fatalf("edit account Calendar switch must remain interactive before discovery: %s", editCalendarSwitch)
	}
	if strings.Contains(editCalendarSwitch, `hx-post="/api/accounts/calendar-account/services"`) {
		t.Fatalf("Calendar switch should be saved by its Next action, not immediately on change: %s", editCalendarSwitch)
	}
	for _, want := range []string{
		"Calendar sync",
		"Microsoft Calendar access",
		"Discover calendars",
		`/api/accounts/calendar-account/calendar/discover`,
		`data-wizard-service-switch="calendar"`,
		`data-on-htmx-before-request='["handleEditAccountSaveStart","$event"]'`,
		`data-on-htmx-after-request='["handleEditAccountSaveResult","$event"]'`,
		`hx-target="#edit-account-save-status"`,
		`data-wizard-step="4"`,
		`data-wizard-step="5"`,
		`data-wizard-footer-step="5"`,
		`data-on-click='["editWizardGo",4]'`,
	} {
		if !strings.Contains(editOut.String(), want) {
			t.Fatalf("edit account dialog missing Calendar marker %q: %s", want, editOut.String())
		}
	}
	for name, html := range map[string]string{"add": addOut.String() + postCreateOut.String(), "edit": editOut.String()} {
		for _, want := range []string{"Next", "wizardServiceNext"} {
			if !strings.Contains(html, want) {
				t.Fatalf("%s account dialog missing wizard navigation marker %q: %s", name, want, html)
			}
		}
		for _, forbidden := range []string{"Setup Contacts", "Save and continue"} {
			if strings.Contains(html, forbidden) {
				t.Fatalf("%s account dialog still renders obsolete wizard action %q: %s", name, forbidden, html)
			}
		}
	}
	if !strings.Contains(postCreateOut.String(), `data-wizard-contact-form`) {
		t.Fatalf("post-create account wizard is missing the contact Next form")
	}
	// Editing ends its mail steps with 1.d, which tests before saving; an
	// account without typed mail settings tests its saved connection there.
	for _, want := range []string{"Test and save", `id="edit-account-test-results"`, `data-test-url="/api/accounts/calendar-account/test?wizard=check"`, `data-test-typed="false"`, `data-account-test-anyway`, `data-account-test-retest`, `data-account-test-save`, `data-account-test-close`, "Continue to Contacts", `data-on-click='["wizardServiceNext","$this","calendar","done"]'`} {
		if !strings.Contains(editOut.String(), want) {
			t.Fatalf("edit account wizard missing test-before-save marker %q: %s", want, editOut.String())
		}
	}
	for _, gone := range []string{"Finish", "Test results", `data-wizard-test-results`} {
		if strings.Contains(editOut.String(), gone) {
			t.Fatalf("edit account wizard still has the old Finish step (%q): %s", gone, editOut.String())
		}
	}
	var typedOut bytes.Buffer
	if err := EditAccountDialog(models.EditAccountData{AccountID: "password-account", Provider: "imap", AuthMethod: "plain", EmailAddress: "ana@example.test"}).Render(context.Background(), &typedOut); err != nil {
		t.Fatalf("EditAccountDialog.Render() for a password account error = %v", err)
	}
	for _, want := range []string{`data-test-url="/api/accounts/password-account/test-changes"`, `data-test-typed="true"`} {
		if !strings.Contains(typedOut.String(), want) {
			t.Fatalf("password account edit wizard should test the typed settings (%q): %s", want, typedOut.String())
		}
	}
	// Adding tests the typed settings on their own Email step (1.d), before the
	// account exists, so the steps shown after creating it don't test again.
	for _, want := range []string{`data-add-account-test-results`, "Test and create", `data-account-test-anyway`, `data-account-test-retest`, `data-account-test-save`, `data-account-test-close`, "Continue to Contacts"} {
		if !strings.Contains(addOut.String(), want) {
			t.Fatalf("add account dialog missing test-before-create marker %q: %s", want, addOut.String())
		}
	}
	for _, gone := range []string{"Finish", "Ready to use"} {
		if strings.Contains(addOut.String(), gone) {
			t.Fatalf("add account dialog still has a Finish step (%q): %s", gone, addOut.String())
		}
	}
	for _, want := range []string{`data-add-account-created`, `data-on-click='["wizardServiceNext","$this","calendar","done"]'`} {
		if !strings.Contains(postCreateOut.String(), want) {
			t.Fatalf("post-create account wizard missing %q: %s", want, postCreateOut.String())
		}
	}
	if strings.Contains(postCreateOut.String(), `data-wizard-test-results`) {
		t.Fatalf("post-create account wizard tests the connection again: %s", postCreateOut.String())
	}

	var gmailOut bytes.Buffer
	if err := EditAccountDialog(models.EditAccountData{
		AccountID:    "gmail-calendar-account",
		Provider:     "gmail",
		EmailAddress: "calendar@gmail.com",
		DisplayName:  "Calendar Gmail",
	}).Render(context.Background(), &gmailOut); err != nil {
		t.Fatalf("EditAccountDialog.Render() for Gmail error = %v", err)
	}
	for _, want := range []string{
		"Google Calendar access",
		"Discover calendars",
		`/api/accounts/gmail-calendar-account/calendar/discover`,
		`data-calendar-discovery-form`,
		`data-calendar-discovery-label`,
		`["handleCalendarDiscoveryStart","$event"]`,
		`["handleCalendarDiscoveryResult","$event"]`,
		`data-wizard-service-always-active="true"`,
	} {
		if !strings.Contains(gmailOut.String(), want) {
			t.Fatalf("Gmail edit dialog missing Calendar setup marker %q: %s", want, gmailOut.String())
		}
	}
	if strings.Contains(gmailOut.String(), "Reconnect Google") {
		t.Fatal("Gmail Calendar setup should use the account actions menu for reconnecting")
	}
}

func TestCalendarSyncSettingsRenderSelectableSources(t *testing.T) {
	var out bytes.Buffer
	if err := CalendarSyncSettings(models.EditAccountData{
		AccountID:    "calendar-account",
		Provider:     "outlook",
		EmailAddress: "calendar@outlook.com",
		CalendarSync: models.CalendarSyncConfig{
			Enabled:             true,
			SourceCount:         2,
			SelectedSourceCount: 1,
			Sources: []models.CalendarSource{
				{ID: "primary-source", Name: "Primary", TimeZone: "Europe/Prague", AccessRole: "owner", IsPrimary: true, IsSelected: true, Color: "#4285f4"},
				{ID: "team-source", Name: "Team", AccessRole: "reader", IsSelected: false, Color: "#34a853"},
			},
		},
	}).Render(context.Background(), &out); err != nil {
		t.Fatalf("CalendarSyncSettings.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		"Selected calendars",
		"Primary",
		"Team",
		"Europe/Prague · Owner",
		"Read only",
		"1 of 2 selected",
		`data-calendar-source-form`,
		`name="source_id"`,
		`/api/accounts/calendar-account/calendar/sources`,
		"Your choices are saved when you click Done.",
		"max-h-56",
		"overflow-y-auto",
		"p-3 text-xs",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("calendar source selector missing %q: %s", want, html)
		}
	}
}

// A JMAP account chooses between JMAP and CalDAV calendars, starting on JMAP
// unless its calendars already come from CalDAV; an IMAP account has only
// CalDAV.
func TestCalendarSyncSettingsOfferJMAPToJMAPAccounts(t *testing.T) {
	render := func(data models.EditAccountData) string {
		t.Helper()
		var out bytes.Buffer
		if err := CalendarSyncSettings(data).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	fresh := render(models.EditAccountData{AccountID: "a1", Provider: "jmap", EmailAddress: "lena@example.test"})
	for _, want := range []string{`name="calendar_protocol" value="jmap"`, "Sync calendars over", `checked name="calendar_protocol_choice" value="jmap"`, `data-calendar-protocol="caldav"`, "Calendars come from the same JMAP server"} {
		if !strings.Contains(fresh, want) {
			t.Errorf("new JMAP account form missing %q", want)
		}
	}
	onCalDAV := render(models.EditAccountData{AccountID: "a1", Provider: "jmap", EmailAddress: "lena@example.test",
		CalendarSync: models.CalendarSyncConfig{Protocol: "caldav", CalDAVBaseURL: "https://dav.example.test/", SourceCount: 1, Sources: []models.CalendarSource{{ID: "s1", Name: "Home"}}}})
	if !strings.Contains(onCalDAV, `name="calendar_protocol" value="caldav"`) || !strings.Contains(onCalDAV, `checked name="calendar_protocol_choice" value="caldav"`) {
		t.Errorf("JMAP account on CalDAV doesn't start on CalDAV")
	}
	imap := render(models.EditAccountData{AccountID: "a2", Provider: "imap", EmailAddress: "sam@example.test"})
	if strings.Contains(imap, "calendar_protocol") || !strings.Contains(imap, `name="caldav_url"`) {
		t.Errorf("IMAP account form offers JMAP or lacks CalDAV")
	}
}

func TestConnectionTestResultsUseProviderLayoutAndStatusColors(t *testing.T) {
	results := []models.ConnectionTestResult{{Service: "gmail", Message: "Gmail API mail access successful", Success: true}}
	var successOut bytes.Buffer
	if err := ConnectionTestResults(results, "gmail-account", "edit").Render(context.Background(), &successOut); err != nil {
		t.Fatalf("ConnectionTestResults() success render error = %v", err)
	}
	successHTML := successOut.String()
	for _, want := range []string{
		`class="grid grid-cols-1 gap-3"`,
		"bg-emerald-500/10",
		"text-emerald-700",
		"Gmail API mail access successful",
	} {
		if !strings.Contains(successHTML, want) {
			t.Fatalf("successful provider result missing %q: %s", want, successHTML)
		}
	}
	if strings.Contains(successHTML, "sm:grid-cols-2") {
		t.Fatalf("single provider result should use the full-width layout: %s", successHTML)
	}

	var failureOut bytes.Buffer
	if err := ConnectionTestResults([]models.ConnectionTestResult{{Service: "graph", Error: "token expired", Message: "Microsoft Graph mail access"}}, "outlook-account", "edit").Render(context.Background(), &failureOut); err != nil {
		t.Fatalf("ConnectionTestResults() failure render error = %v", err)
	}
	failureHTML := failureOut.String()
	for _, want := range []string{"bg-destructive/10", "text-destructive", "token expired"} {
		if !strings.Contains(failureHTML, want) {
			t.Fatalf("failed provider result missing %q: %s", want, failureHTML)
		}
	}
}

func renderedWizardButtonForStep(html, marker string) string {
	markerIndex := strings.Index(html, marker)
	if markerIndex < 0 {
		return ""
	}
	start := strings.LastIndex(html[:markerIndex], "<button")
	if start < 0 {
		return ""
	}
	endOffset := strings.Index(html[markerIndex:], "</button>")
	if endOffset < 0 {
		return ""
	}
	return html[start : markerIndex+endOffset+len("</button>")]
}

func renderedWizardSwitchForService(html, service string) string {
	marker := `data-wizard-service-switch="` + service + `"`
	markerIndex := strings.Index(html, marker)
	if markerIndex < 0 {
		return ""
	}
	start := strings.LastIndex(html[:markerIndex], "<input")
	if start < 0 {
		return ""
	}
	endOffset := strings.Index(html[markerIndex:], ">")
	if endOffset < 0 {
		return ""
	}
	return html[start : markerIndex+endOffset+1]
}

func TestEditAccountEmailSwitchSavesIndependentlyOfMailSetup(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook", "imap", "jmap", "icloud"} {
		t.Run(provider, func(t *testing.T) {
			var out bytes.Buffer
			if err := EditAccountDialog(models.EditAccountData{
				AccountID: "contacts-only", Provider: provider,
			}).Render(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			markup := out.String()
			switchHTML := html.UnescapeString(renderedWizardSwitchForService(markup, "email"))
			if !strings.Contains(switchHTML, `data-on-change="["saveWizardEmailService","$this"]"`) {
				t.Fatalf("Email switch must use the explicit boolean save action: %s", switchHTML)
			}
			for _, want := range []string{`data-wizard-footer-step="email-off"`, "Done", "Continue to Contacts"} {
				if !strings.Contains(markup, want) {
					t.Errorf("missing Email-off control %q", want)
				}
			}
			if strings.Contains(markup, `data-wizard-service-status="email"`) || strings.Contains(markup, "Email is off.") {
				t.Error("Email switch must not add status text between the sections or in the footer")
			}
		})
	}
}

func TestAccountDiscoveryRequiresExplicitCandidateSelection(t *testing.T) {
	// The add account dialog's script is in settings-page.js.
	data, err := os.ReadFile("../../assets/js/settings-page.js")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	if strings.Contains(script, "applyMailDiscoveryCandidate(0);") {
		t.Fatal("mail discovery still automatically applies the first candidate")
	}
	if !strings.Contains(script, "js.settings.discovery.choose") {
		t.Fatal("mail discovery does not ask the user to choose a candidate")
	}
}

func TestThemeClassKeepsExpressLight(t *testing.T) {
	for _, tc := range []struct {
		settings map[string]string
		want     string
	}{
		{map[string]string{"theme": "dark", "theme_style": "classic"}, "dark"},
		{map[string]string{"theme": "dark", "theme_style": "express"}, ""},
		{map[string]string{"theme": "light", "theme_style": "express"}, ""},
		{map[string]string{"theme_style": "minimal"}, "dark"},
	} {
		if got := themeClass(tc.settings); got != tc.want {
			t.Errorf("themeClass(%v) = %q, want %q", tc.settings, got, tc.want)
		}
	}
}

func TestAppearanceTabThemeColorActions(t *testing.T) {
	render := func(settings map[string]string) string {
		t.Helper()
		var out bytes.Buffer
		if err := SettingsAppearanceTab(settings).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	discardHidden := func(html, style string) bool {
		return strings.Contains(html, `<span class="hidden" data-theme-colors-discard-wrap="`+style+`">`)
	}

	html := render(map[string]string{"theme_style": "classic"})
	for _, style := range []string{"classic", "minimal"} {
		if !strings.Contains(html, `data-theme-colors-edit="`+style+`"`) {
			t.Errorf("%s card has no edit button", style)
		}
		if !discardHidden(html, style) {
			t.Errorf("%s discard should be hidden without changes", style)
		}
	}
	if strings.Contains(html, `data-theme-colors-edit="express"`) {
		t.Fatal("Express should not be editable")
	}
	if !strings.Contains(html, `data-theme-colors-row="primary"`) || !strings.Contains(html, `data-theme-colors-row="sidebar-ring"`) {
		t.Fatal("editor rows missing")
	}

	html = render(map[string]string{"theme_style": "classic", "theme_colors_minimal": `{"dark":{"primary":"#1d4ed8"}}`})
	if discardHidden(html, "minimal") {
		t.Fatal("minimal has changes but no discard button")
	}
	if !discardHidden(html, "classic") {
		t.Fatal("classic has no changes but shows discard")
	}
}

func TestThemeColorsStyleWritesEachStyle(t *testing.T) {
	settings := map[string]string{"theme_colors_classic": `{"light":{"primary":"#1d4ed8"}}`, "theme_colors_minimal": `{"light":{"primary":"bad"}}`}
	var out bytes.Buffer
	if err := ThemeColorsStyle(settings).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if !strings.Contains(html, `<style data-theme-colors="classic">:is(html,[data-theme-preview],[data-theme-probe])[data-theme="classic"]:not(.dark){--primary:#1d4ed8;}`) {
		t.Fatalf("classic block missing: %s", html)
	}
	if !strings.Contains(html, `<style data-theme-colors="minimal"></style>`) {
		t.Fatalf("invalid minimal changes should leave an empty block: %s", html)
	}
}

func TestThemeLookAttributes(t *testing.T) {
	for _, tc := range []struct {
		style  string
		depth  string
		corner string
	}{
		{"minimal", "flat", "square"},
		{"classic", "", ""},
		{"express", "", ""},
		{"custom", "flat", ""},
	} {
		attrs := themeLookAttributes(map[string]string{"theme_style": tc.style, "custom_theme": `{"seed":"#16a34a","sidebar":"dark","depth":"flat","corners":"large"}`})
		if got, _ := attrs["data-depth"].(string); got != tc.depth {
			t.Errorf("%s data-depth = %q, want %q", tc.style, got, tc.depth)
		}
		if got, _ := attrs["data-corners"].(string); got != tc.corner {
			t.Errorf("%s data-corners = %q, want %q", tc.style, got, tc.corner)
		}
	}
}

// The Custom theme is shown in its own mode, whatever the color mode setting.
func TestCustomThemeKeepsItsMode(t *testing.T) {
	dark := `{"mode":"dark","seed":"#16a34a","sidebar":"dark","depth":"raised","corners":"medium"}`
	light := `{"mode":"light","seed":"#16a34a","sidebar":"dark","depth":"raised","corners":"medium"}`
	for _, tc := range []struct {
		settings map[string]string
		want     string
	}{
		{map[string]string{"theme_style": "custom", "theme": "light", "custom_theme": dark}, "dark"},
		{map[string]string{"theme_style": "custom", "theme": "dark", "custom_theme": light}, ""},
		{map[string]string{"theme_style": "classic", "theme": "dark", "custom_theme": light}, "dark"},
		{map[string]string{"theme_style": "custom", "theme": "dark"}, "dark"},
	} {
		if got := themeClass(tc.settings); got != tc.want {
			t.Errorf("themeClass(%v) = %q, want %q", tc.settings, got, tc.want)
		}
	}
}

func TestEachCustomThemeKeepsItsHandEdits(t *testing.T) {
	list := `[{"id":"a1","name":"Day","seed":"#16a34a","sidebar":"darker","depth":"raised","corners":"medium","colors":{"light":{"primary":"#111111"}}},` +
		`{"id":"b2","name":"Night","seed":"#2563eb","sidebar":"lighter","depth":"flat","corners":"square","colors":{"light":{"primary":"#222222"}}}]`
	settings := map[string]string{"custom_themes": list, "custom_theme_active": "b2", "theme_colors_custom": `{"light":{"primary":"#333333"}}`}
	css := themeColorsCSS(settings, "custom")
	if !strings.Contains(css, "--primary:#222222;") || strings.Contains(css, "#111111") || strings.Contains(css, "#333333") {
		t.Fatalf("Custom hand edits = %s, want the active theme's", css)
	}
	if !themeColorsChanged(settings, "custom") {
		t.Fatal("the active theme has hand edits")
	}
	settings["custom_theme_active"] = "a1"
	if css := themeColorsCSS(settings, "custom"); !strings.Contains(css, "#111111") {
		t.Fatalf("after switching, hand edits = %s", css)
	}
}

func TestActiveCustomThemeDrawsThePage(t *testing.T) {
	list := `[{"id":"a1","name":"Day","mode":"light","seed":"#16a34a","sidebar":"darker","depth":"raised","corners":"medium"},` +
		`{"id":"b2","name":"Night","mode":"dark","seed":"#2563eb","sidebar":"lighter","depth":"flat","corners":"square"}]`
	settings := map[string]string{"theme_style": "custom", "theme": "light", "custom_themes": list, "custom_theme_active": "b2"}
	if got := themeClass(settings); got != "dark" {
		t.Errorf("themeClass = %q, want the active theme's dark", got)
	}
	if attrs := themeLookAttributes(settings); attrs["data-depth"] != "flat" || attrs["data-corners"] != "square" {
		t.Errorf("themeLookAttributes = %v, want the active theme's look", attrs)
	}
	settings["custom_theme_active"] = "a1"
	if got := themeClass(settings); got != "" {
		t.Errorf("themeClass = %q after switching to the light theme", got)
	}
	if got := themeStyle(map[string]string{"theme_style": "custom", "custom_themes": `[]`, "custom_theme": `{"seed":"#16a34a","sidebar":"dark","depth":"raised","corners":"medium"}`}); got != "classic" {
		t.Errorf("themeStyle = %q with every theme deleted, want classic", got)
	}
}

func TestCustomThemeNeedsASavedTheme(t *testing.T) {
	saved := `{"seed":"#16a34a","sidebar":"dark","depth":"raised","corners":"medium"}`
	if got := themeStyle(map[string]string{"theme_style": "custom", "custom_theme": saved}); got != "custom" {
		t.Fatalf("themeStyle = %q, want custom", got)
	}
	for _, settings := range []map[string]string{
		{"theme_style": "custom"},
		{"theme_style": "custom", "custom_theme": `{"seed":"green"}`},
	} {
		if got := themeStyle(settings); got != "classic" {
			t.Errorf("themeStyle(%v) = %q, want classic", settings, got)
		}
	}
}

func TestAppearanceTabCustomThemeCard(t *testing.T) {
	render := func(settings map[string]string) string {
		t.Helper()
		var out bytes.Buffer
		if err := SettingsAppearanceTab(settings).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	// card is a Custom theme card's radio tag.
	card := func(html, id string) string {
		t.Helper()
		tag := regexp.MustCompile(`<input[^>]*data-custom-theme-id="` + id + `"[^>]*>`).FindString(html)
		if tag == "" {
			t.Fatalf("no radio for theme %s", id)
		}
		return tag
	}
	checked := regexp.MustCompile(`\schecked[\s/>]`)
	html := render(map[string]string{"theme_style": "classic"})
	if strings.Contains(html, `data-theme-card="custom"`) {
		t.Fatal("no Custom card should show before a theme is built")
	}
	if !strings.Contains(html, `id="custom-theme-dialog"`) || !strings.Contains(html, `data-custom-theme-build`) {
		t.Fatal("theme builder missing")
	}
	for _, want := range []string{`data-custom-theme-seed-option="#16a34a"`, `aria-label="Complementary"`, `name="custom_theme_tint" value="none"`, `data-custom-theme-name`} {
		if !strings.Contains(html, want) {
			t.Errorf("theme builder lacks %s", want)
		}
	}

	// The theme saved before names shows as "My theme".
	html = render(map[string]string{"theme_style": "custom", "custom_theme": `{"seed":"#16a34a","sidebar":"dark","depth":"raised","corners":"medium"}`})
	for _, want := range []string{`id="custom-theme-card-theme1"`, `>My theme</span>`, `data-custom-theme-edit="theme1"`, `data-theme-colors-edit="custom"`} {
		if !strings.Contains(html, want) {
			t.Errorf("Custom card lacks %s", want)
		}
	}
	if !checked.MatchString(card(html, "theme1")) {
		t.Error("the theme saved before names should be checked")
	}

	list := `[{"id":"a1","name":"Day <b>","seed":"#16a34a","sidebar":"darker","depth":"raised","corners":"medium"},` +
		`{"id":"b2","name":"Night","mode":"dark","seed":"#2563eb","sidebar":"lighter","depth":"flat","corners":"square","colors":{"dark":{"primary":"#123456"}}}]`
	html = render(map[string]string{"theme_style": "custom", "custom_themes": list, "custom_theme_active": "b2"})
	if strings.Count(html, `data-theme-card="custom"`) != 2 {
		t.Fatal("want a card per saved theme")
	}
	if !strings.Contains(html, `data-custom-theme-duplicate="a1"`) || strings.Contains(html, `Delete a theme to make room`) {
		t.Error("each card should offer Duplicate while there is room")
	}
	if !checked.MatchString(card(html, "b2")) || checked.MatchString(card(html, "a1")) {
		t.Error("only the active theme's card should be checked")
	}
	if !strings.Contains(html, `Day &lt;b&gt;`) {
		t.Error("theme names should be escaped")
	}
	// Each card is drawn in its own colors, hand edits included.
	if !strings.Contains(html, `#custom-theme-card-b2 [data-theme-preview]{--radius:0px;`) || !strings.Contains(html, `--primary:#123456;`) {
		t.Error("cards lack their own palettes")
	}
	full := make([]string, themebuilder.MaxThemes)
	for i := range full {
		full[i] = fmt.Sprintf(`{"id":"t%d","name":"Theme","seed":"#16a34a","sidebar":"darker","depth":"raised","corners":"medium"}`, i)
	}
	html = render(map[string]string{"custom_themes": "[" + strings.Join(full, ",") + "]"})
	if !strings.Contains(html, `as many as Gofer keeps`) || !strings.Contains(html, `disabled data-custom-theme-build`) {
		t.Error("New theme should be disabled with the most themes saved")
	}
	if strings.Count(html, `Delete a theme to make room`) != themebuilder.MaxThemes {
		t.Error("Duplicate should say why it is unavailable on every card")
	}
}

func TestThemeColorsStyleWritesCustomPaletteFirst(t *testing.T) {
	settings := map[string]string{
		"custom_theme":        `{"seed":"#16a34a","sidebar":"dark","depth":"raised","corners":"medium"}`,
		"theme_colors_custom": `{"light":{"primary":"#123456"}}`,
	}
	var out bytes.Buffer
	if err := ThemeColorsStyle(settings).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	palette := strings.Index(html, `<style data-custom-theme>[data-theme="custom"]{--radius:0.65rem;}`)
	edits := strings.Index(html, `--primary:#123456;`)
	if palette < 0 || edits < 0 || palette > edits {
		t.Fatalf("palette should come before hand edits: %s", html)
	}
}

// renderOutlookPushControl renders the card of an Outlook account with an
// Inbox chosen for IMAP IDLE.
func renderOutlookPushControl(t *testing.T, push models.OutlookPushSettings) string {
	t.Helper()
	account := models.AccountSyncStatus{
		AccountID: push.AccountID, AccountName: "Work", AccountEmail: "alex@example.com", Provider: "outlook",
		Folders:     []models.FolderSyncStatus{{ID: "acc_inbox", Name: "Inbox", RemoteID: "Inbox", Role: "inbox", Icon: "inbox", IsIDLE: true}},
		OutlookPush: &push,
	}
	var out bytes.Buffer
	if err := OutlookPushControl(account, 5).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// inputTag is the HTML of the input with id.
func inputTag(t *testing.T, html, id string) string {
	t.Helper()
	at := strings.Index(html, `id="`+id+`"`)
	if at < 0 {
		t.Fatalf("no input %s in %s", id, html)
	}
	start := strings.LastIndex(html[:at], "<input")
	return html[start : at+strings.Index(html[at:], ">")+1]
}

// inputChecked reports whether the input with id is checked: its checked
// attribute, not the radio's checked: style classes.
func inputChecked(t *testing.T, html, id string) bool {
	t.Helper()
	return regexp.MustCompile(`\schecked(\s|/?>)`).MatchString(inputTag(t, html, id))
}

func TestOutlookPushControlStates(t *testing.T) {
	render := func(push models.OutlookPushSettings) string {
		t.Helper()
		return renderOutlookPushControl(t, push)
	}

	off := render(models.OutlookPushSettings{AccountID: "acc", Enabled: true})
	if !strings.Contains(off, `id="outlook-push-acc-notifications"`) || !strings.Contains(off, "disabled") || !strings.Contains(off, "GOFER_OUTLOOK_WEBHOOKS=true") || strings.Contains(off, "Test connection") {
		t.Fatalf("control with notifications off on the server = %s", off)
	}
	if !strings.Contains(off, "data-sync-autosave-ignore") {
		t.Fatal("the sync form would save the control's changes")
	}
	managed := render(models.OutlookPushSettings{AccountID: "acc", Enabled: true, Managed: true})
	if strings.Contains(managed, "GOFER_OUTLOOK_WEBHOOKS") || !strings.Contains(managed, "administrator") {
		t.Fatalf("managed control names server settings = %s", managed)
	}

	subscribed := render(models.OutlookPushSettings{AccountID: "acc", Enabled: true, Available: true, Subscribed: true, Expires: time.Now().Add(70 * time.Hour)})
	if !strings.Contains(subscribed, "Working") || strings.Contains(subscribed, "days") || !strings.Contains(subscribed, `hx-post="/api/settings/accounts/acc/outlook-push/check"`) {
		t.Fatalf("subscribed control = %s", subscribed)
	}
	refused := render(models.OutlookPushSettings{AccountID: "acc", Enabled: true, Available: true, Checked: true, CheckError: "Subscription validation request failed."})
	if !strings.Contains(refused, "Microsoft says: Subscription validation request failed.") {
		t.Fatalf("refused check = %s", refused)
	}
	failing := render(models.OutlookPushSettings{AccountID: "acc", Enabled: true, Available: true, Error: "Forbidden", RetryAt: time.Now().Add(10 * time.Minute)})
	if !strings.Contains(failing, "Not working") || !strings.Contains(failing, "Microsoft says: Forbidden") || strings.Contains(failing, "minutes") {
		t.Fatalf("failing subscription = %s", failing)
	}
	idle := render(models.OutlookPushSettings{AccountID: "acc", Available: true})
	if !inputChecked(t, idle, "outlook-push-acc-idle") || inputChecked(t, idle, "outlook-push-acc-notifications") {
		t.Fatalf("control with IMAP IDLE chosen = %s", idle)
	}
	// Webhooks that are off on the server leave IMAP IDLE chosen.
	if !inputChecked(t, off, "outlook-push-acc-idle") {
		t.Fatalf("IMAP IDLE isn't chosen while webhooks are off = %s", off)
	}
}

// Each option has its info button, which the stylesheet shows only while the
// option is folded, and its body, which opens only while it's chosen. Picking
// an option saves it and brings back only the webhook option's state, so the
// folder grid beside it isn't replaced mid-animation.
func TestOutlookPushControlFoldsTheOtherOption(t *testing.T) {
	html := renderOutlookPushControl(t, models.OutlookPushSettings{AccountID: "acc", Enabled: true, Available: true, Subscribed: true})
	for _, want := range []string{
		`aria-label="About Webhook notifications"`,
		`aria-label="About IMAP IDLE"`,
		`hx-target="#outlook-push-acc-webhooks"`,
		`id="outlook-push-acc-webhooks"`,
		`data-idle-zone="acc"`,
		`data-poll-zone="acc"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("card missing %q: %s", want, html)
		}
	}
	if got := strings.Count(html, `class="outlook-push-reveal"`); got != 2 {
		t.Fatalf("%d folding bodies, want one per option", got)
	}
	if got := strings.Count(html, "data-outlook-push-folded"); got != 2 {
		t.Fatalf("%d info buttons, want one per option", got)
	}
	if strings.Contains(html, `hx-target="#outlook-push-acc"`) {
		t.Fatalf("a choice still replaces the whole card: %s", html)
	}
}

// The IMAP IDLE option asks an account that never allowed IMAP to sign in
// again, with a button that submits the account's Reconnect form.
func TestOutlookPushControlAsksToSignInAgain(t *testing.T) {
	note := func(html string) string {
		t.Helper()
		at := strings.Index(html, `data-outlook-sign-in-note="acc"`)
		if at < 0 {
			t.Fatalf("no sign-in note in %s", html)
		}
		start := strings.LastIndex(html[:at], "<div")
		return html[start : at+strings.Index(html[at:], ">")+1]
	}
	allowed := renderOutlookPushControl(t, models.OutlookPushSettings{AccountID: "acc", Enabled: true})
	if !strings.Contains(note(allowed), "hidden") {
		t.Fatalf("the note shows for an account that may be watched: %s", note(allowed))
	}
	needed := renderOutlookPushControl(t, models.OutlookPushSettings{AccountID: "acc", Enabled: true, SignInRequired: true})
	if strings.Contains(note(needed), "hidden") || !strings.Contains(needed, `form="outlook-reauth-acc"`) || !strings.Contains(needed, "Reconnect it to allow that.") {
		t.Fatalf("the note doesn't ask to sign in again: %s", needed)
	}
}

// The card shows each subscription's state on its own line, and the badge
// says the notifications work only when every one the account needs does.
func TestOutlookPushControlShowsEachService(t *testing.T) {
	render := func(push models.OutlookPushSettings) string {
		t.Helper()
		return renderOutlookPushControl(t, push)
	}
	base := models.OutlookPushSettings{AccountID: "acc", Enabled: true, Available: true, Subscribed: true}

	push := base
	push.Services = []models.OutlookPushServiceState{{Service: "calendar", Synced: true, Subscribed: true}, {Service: "contacts"}}
	html := render(push)
	if !strings.Contains(html, "Working") || !strings.Contains(html, `data-outlook-push-service="working"`) || !strings.Contains(html, "Contacts not synced") {
		t.Fatalf("calendar working, contacts not synced = %s", html)
	}

	push = base
	push.Services = []models.OutlookPushServiceState{{Service: "calendar", Synced: true, Subscribed: true}, {Service: "contacts", Synced: true, Error: "Forbidden"}}
	html = render(push)
	if !strings.Contains(html, "Not working") || !strings.Contains(html, "Contacts: Forbidden") || !strings.Contains(html, `data-outlook-push-service="failing"`) {
		t.Fatalf("contacts failing = %s", html)
	}

	push = base
	push.Services = []models.OutlookPushServiceState{{Service: "calendar", Synced: true}, {Service: "contacts", Synced: true, Checked: true}}
	html = render(push)
	if strings.Contains(html, ">Working<") || !strings.Contains(html, "Starting") {
		t.Fatalf("calendar not set up yet = %s", html)
	}
}

// An account card can be moved by its handle or its menu, except while the
// account is being deleted.
func TestSettingsAccountCardCanBeReordered(t *testing.T) {
	account := models.Account{ID: "acc-home", Name: "Home", Email: "home@example.com", Provider: "imap"}
	var out bytes.Buffer
	if err := SettingsAccountCard(account).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsAccountCard.Render() error = %v", err)
	}
	html := out.String()
	for _, want := range []string{
		`data-account-order-handle`,
		`aria-label="Reorder Home. Drag, or use the arrow keys"`,
		`data-account-move="up"`,
		`data-account-move="down"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("account card lacks %q:\n%s", want, html)
		}
	}

	account.IsDeleting = true
	out.Reset()
	if err := SettingsAccountCard(account).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsAccountCard.Render() error = %v", err)
	}
	if html := out.String(); strings.Contains(html, `data-account-order-handle`) || strings.Contains(html, `data-account-move=`) {
		t.Fatalf("account being deleted can be moved:\n%s", html)
	}
}

// Appearance offers how scrollbars show, and the page carries the choice
// from its first paint; always showing them, the default, adds nothing.
func TestAppearanceScrollbarsFollowTheSavedChoice(t *testing.T) {
	for _, tc := range []struct {
		style, mode, saved, want string
	}{
		{"classic", "light", "", "show"},
		{"classic", "dark", "scrolling", "scrolling"},
		{"minimal", "light", "hide", "hide"},
		{"minimal", "dark", "show", "show"},
		{"express", "light", "sideways", "show"},
		{"express", "dark", "hide", "hide"},
	} {
		t.Run(tc.style+"/"+tc.mode+"/"+tc.saved, func(t *testing.T) {
			settings := map[string]string{"theme_style": tc.style, "theme": tc.mode}
			if tc.saved != "" {
				settings["scrollbars"] = tc.saved
			}
			var out bytes.Buffer
			if err := SettingsLayout(nil, models.SyncSettings{}, "appearance", settings, nil).Render(t.Context(), &out); err != nil {
				t.Fatalf("render Appearance settings: %v", err)
			}
			html := out.String()
			opening, _, _ := strings.Cut(html, "<head>")
			attr := regexp.MustCompile(`data-scrollbars="([a-z]+)"`).FindStringSubmatch(opening)
			got := "show"
			if attr != nil {
				got = attr[1]
			}
			if got != tc.want || (tc.want == "show" && attr != nil) {
				t.Errorf("page scrollbars = %q (attribute %v), want %q", got, attr != nil, tc.want)
			}
			input := regexp.MustCompile(`<input[^>]*name="scrollbars"[^>]*>`).FindString(html)
			if !strings.Contains(input, `value="`+tc.want+`"`) {
				t.Errorf("Scrollbars choice = %q, want value %q", input, tc.want)
			}
		})
	}
}

// The Appearance page offers how message bodies look, showing the saved
// choice and following the theme until one is made.
func TestSettingsAppearanceShowsTheMessageStyle(t *testing.T) {
	for _, tt := range []struct{ saved, label, selected string }{
		{"", "Follow theme", "theme"},
		{"original", "Original", "original"},
		{"text", "Show plain text", "text"},
		{"sepia", "Follow theme", "theme"},
	} {
		var out bytes.Buffer
		if err := SettingsAppearanceTab(map[string]string{"email_body_style": tt.saved}).Render(context.Background(), &out); err != nil {
			t.Fatalf("SettingsAppearanceTab.Render() error = %v", err)
		}
		html := out.String()
		picker := html[strings.Index(html, "data-email-body-style-picker"):]
		for _, want := range []string{`name="email_body_style"`, tt.label} {
			if !strings.Contains(picker, want) {
				t.Fatalf("saved %q: message style picker lacks %q:\n%.1500s", tt.saved, want, picker)
			}
		}
		if !selectedItem(picker, tt.selected) {
			t.Fatalf("saved %q: %q isn't the selected style:\n%.1500s", tt.saved, tt.selected, picker)
		}
	}
}

func TestSettingsAppearanceAttachmentPosition(t *testing.T) {
	for _, tt := range []struct{ saved, selected string }{
		{"", "top"},
		{"bottom", "bottom"},
		{"unknown", "top"},
	} {
		t.Run(tt.saved, func(t *testing.T) {
			var out bytes.Buffer
			settings := map[string]string{"attachment_position": tt.saved}
			if err := attachmentPositionSettingRow(settings).Render(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			markup := out.String()
			for _, want := range []string{"Attachment position", "Show attachments above or below the message.", "Top", "Bottom", `name="attachment_position"`, `aria-labelledby="attachment-position-label"`} {
				if !strings.Contains(markup, want) {
					t.Errorf("attachment position control lacks %q", want)
				}
			}
			if !selectedItem(markup, tt.selected) {
				t.Errorf("expected %q to be selected", tt.selected)
			}
		})
	}
}

// Highlighting unread messages is off until it is turned on.
func TestSettingsMailOffersHighlightingUnread(t *testing.T) {
	for _, tt := range []struct {
		saved string
		on    bool
	}{{"", false}, {"false", false}, {"true", true}} {
		var out bytes.Buffer
		if err := SettingsComposeDisplayTab(map[string]string{"mail_highlight_unread": tt.saved}, nil).Render(context.Background(), &out); err != nil {
			t.Fatalf("SettingsComposeDisplayTab.Render() error = %v", err)
		}
		markup := out.String()
		if !strings.Contains(markup, "Highlight unread messages") {
			t.Fatal("the list settings lack Highlight unread messages")
		}
		input := regexp.MustCompile(`<input[^>]*data-ui-setting-switch="mail_highlight_unread"[^>]*>`).FindString(markup)
		if input == "" {
			t.Fatal("the switch doesn't save mail_highlight_unread")
		}
		if got := regexp.MustCompile(`\schecked(\s|=|>)`).MatchString(input); got != tt.on {
			t.Errorf("saved %q: on = %v, want %v\n%s", tt.saved, got, tt.on, input)
		}
	}
}

// The Unread color follows Primary in the color editor until it is changed.
func TestThemeColorsDialogUnreadFollowsPrimary(t *testing.T) {
	var out bytes.Buffer
	if err := ThemeColorsDialog().Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `data-theme-colors-row="unread" data-theme-colors-follows="primary"`) {
		t.Error("the Unread color doesn't say that it follows Primary")
	}
}

// Mail settings offer grouping mail by conversation, on until turned off,
// and the thread order only matters while it is on.
func TestSettingsMailOffersConversationGrouping(t *testing.T) {
	for _, tt := range []struct {
		saved   string
		grouped bool
	}{{"", true}, {"true", true}, {"false", false}} {
		var out bytes.Buffer
		if err := SettingsComposeDisplayTab(map[string]string{"group_conversations": tt.saved}, nil).Render(context.Background(), &out); err != nil {
			t.Fatalf("SettingsComposeDisplayTab.Render() error = %v", err)
		}
		html := out.String()
		start := strings.Index(html, `id="group-conversations"`)
		if start < 0 {
			t.Fatalf("saved %q: no conversation grouping switch", tt.saved)
		}
		toggle := html[strings.LastIndex(html[:start], "<input"):]
		toggle = toggle[:strings.Index(toggle, ">")]
		if strings.Contains(toggle, "checked") != tt.grouped {
			t.Fatalf("saved %q: switch %s, want checked %v", tt.saved, toggle, tt.grouped)
		}
		row := html[strings.LastIndex(html[:strings.Index(html, `data-setting-depends-on="group-conversations"`)], "<div"):]
		row = row[:strings.Index(row, ">")]
		if faded := strings.Contains(row, "opacity-50"); faded == tt.grouped {
			t.Fatalf("saved %q: thread order row %s faded %v, want %v", tt.saved, row, faded, !tt.grouped)
		}
	}
}

// Group replies at any time is on until turned off, and can only be changed
// while grouping by subject is on.
func TestSettingsMailOffersLateReplies(t *testing.T) {
	for _, tt := range []struct {
		subject, late     string
		checked, disabled bool
	}{
		{"true", "", true, false},
		{"true", "false", false, false},
		{"false", "true", true, true},
	} {
		var out bytes.Buffer
		settings := map[string]string{"subject_threading": tt.subject, "subject_threading_late_replies": tt.late}
		if err := SettingsComposeDisplayTab(settings, nil).Render(context.Background(), &out); err != nil {
			t.Fatalf("SettingsComposeDisplayTab.Render() error = %v", err)
		}
		html := out.String()
		start := strings.Index(html, `id="subject-threading-late-replies"`)
		if start < 0 {
			t.Fatalf("%v: no group replies at any time switch", settings)
		}
		toggle := html[strings.LastIndex(html[:start], "<input"):]
		toggle = toggle[:strings.Index(toggle, ">")]
		if strings.Contains(toggle, " checked") != tt.checked || strings.Contains(toggle, " disabled") != tt.disabled {
			t.Fatalf("%v: switch %s, want checked %v disabled %v", settings, toggle, tt.checked, tt.disabled)
		}
	}
}

func TestSyncFolderShortName(t *testing.T) {
	for _, test := range []struct{ remote, name, want string }{
		{"INBOX", "INBOX", "INBOX"},
		{"Trash/Test Two", "Test Two", "Trash/Test Two"},
		{"Trash/Test Two/Testing nested", "Testing nested", "Trash/…/Testing nested"},
		{"Trash/Test Two/Nested/Nested three", "Nested three", "Trash/…/Nested three"},
		{"INBOX.Lists.Gofer", "Gofer", "INBOX.….Gofer"},
		{"Archive/2026", "", "Archive/2026"},
	} {
		if got := syncFolderShortName(models.FolderSyncStatus{RemoteID: test.remote, Name: test.remote, FolderName: test.name}); got != test.want {
			t.Fatalf("%q = %q, want %q", test.remote, got, test.want)
		}
	}
}

// A special folder still called by the English name sync gave it shows that
// name in the page's language on its pill, with its path on hover; any other
// folder shows its path, as before.
func TestSyncFolderPillNamesSpecialFoldersInPageLanguage(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), "es")
	for _, test := range []struct {
		folder         models.FolderSyncStatus
		label, tooltip string
	}{
		{models.FolderSyncStatus{ID: "acc_inbox", Name: "INBOX", RemoteID: "INBOX", FolderName: "Inbox", Role: "inbox", Icon: "inbox"}, "Recibidos", "INBOX"},
		{models.FolderSyncStatus{ID: "acc_trash", Name: "Deleted Messages", RemoteID: "Deleted Messages", FolderName: "Trash", Role: "trash", Icon: "trash"}, "Papelera", "Deleted Messages"},
		{models.FolderSyncStatus{ID: "acc_sent", Name: "Sent Items", RemoteID: "Sent Items", FolderName: "Sent Items", Role: "sent", Icon: "send"}, "Sent Items", ""},
		{models.FolderSyncStatus{ID: "acc_old", Name: "Projects/Old", RemoteID: "Projects/Old", FolderName: "Old", Icon: "folder"}, "Projects/Old", ""},
	} {
		var out bytes.Buffer
		if err := syncFolderPill(test.folder, 5, "acc").Render(ctx, &out); err != nil {
			t.Fatalf("syncFolderPill.Render() error = %v", err)
		}
		html := out.String()
		for _, want := range []string{`<span class="truncate">` + test.label + `</span>`, `data-folder-name="` + test.label + `"`} {
			if !strings.Contains(html, want) {
				t.Errorf("%s: pill missing %s: %s", test.folder.RemoteID, want, html)
			}
		}
		if got := syncFolderNeedsFullName(ctx, test.folder); got != (test.tooltip != "") {
			t.Errorf("%s: syncFolderNeedsFullName() = %v, want %v", test.folder.RemoteID, got, test.tooltip != "")
		}
		if test.tooltip != "" && !strings.Contains(html, ">"+test.tooltip+"<") {
			t.Errorf("%s: pill tooltip missing %q: %s", test.folder.RemoteID, test.tooltip, html)
		}
	}
}

// The real-time fallback text names a special folder in the page's language
// too.
func TestIdleFallbackTooltipNamesSpecialFolderInPageLanguage(t *testing.T) {
	text := idleFallbackTooltip(i18n.WithLocale(context.Background(), "es"), models.FolderSyncStatus{
		Name:               "Deleted Messages",
		RemoteID:           "Deleted Messages",
		FolderName:         "Trash",
		Role:               "trash",
		IDLEFallbackReason: "the IDLE connection was closed",
	})
	if want := "Papelera pasó a consulta periódica porque se cerró la conexión IDLE."; text != want {
		t.Fatalf("idleFallbackTooltip() = %q, want %q", text, want)
	}
}

// A unified folder's row in Sync settings names it in the page's language.
func TestUnifiedFolderSettingRowNamesFolderInPageLanguage(t *testing.T) {
	var out bytes.Buffer
	folder := unifiedFolderOption{ID: "inbox", Name: "Inbox", Icon: "inbox"}
	if err := UnifiedFolderSettingRow(folder, nil, nil).Render(i18n.WithLocale(context.Background(), "es"), &out); err != nil {
		t.Fatalf("UnifiedFolderSettingRow.Render() error = %v", err)
	}
	html := out.String()
	if want := `<span id="unified-folder-inbox-label" class="text-sm font-medium text-foreground">Recibidos</span>`; !strings.Contains(html, want) {
		t.Fatalf("row missing %s: %s", want, html)
	}
	if strings.Contains(html, "Inbox") {
		t.Fatalf("row still names the folder Inbox: %s", html)
	}
}

// A Gmail account's Calendar sync offers full calendar access until it has
// it, and then says how to take it back.
func TestGoogleCalendarManageAccess(t *testing.T) {
	render := func(full bool) string {
		t.Helper()
		var out bytes.Buffer
		data := models.EditAccountData{AccountID: "acc", Provider: "gmail", EmailAddress: "person@gmail.com", DisplayName: "Person"}
		data.CalendarSync.FullAccess = full
		if err := GoogleCalendarManageAccess(data).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	limited := render(false)
	for _, want := range []string{"only the calendars it created", `name="calendar_access" value="full"`, `name="flow_action" value="reconnect"`, `name="email_address" value="person@gmail.com"`, "Allow full calendar access"} {
		if !strings.Contains(limited, want) {
			t.Fatalf("limited access missing %q: %s", want, limited)
		}
	}
	full := render(true)
	if !strings.Contains(full, "manages all your Google calendars") || !strings.Contains(full, "myaccount.google.com/connections") || strings.Contains(full, "calendar_access") {
		t.Fatalf("full access = %s", full)
	}
}

// Rename and Delete are offered where the provider allows them: a Google
// calendar the account owns needs Gofer to have created it, or full access;
// one shared with it never can be.
func TestCalendarManageState(t *testing.T) {
	gmail := models.Account{Provider: "gmail", Email: "person@gmail.com", Name: "Person"}
	full := gmail
	full.CalendarFullAccess = true
	for _, test := range []struct {
		account models.Account
		source  models.AccountCalendarSource
		want    string
	}{
		{gmail, models.AccountCalendarSource{Provider: "gmail", AccessRole: "owner", CreatedInGofer: true}, "ok"},
		{gmail, models.AccountCalendarSource{Provider: "gmail", AccessRole: "owner"}, "access"},
		{full, models.AccountCalendarSource{Provider: "gmail", AccessRole: "owner"}, "ok"},
		{full, models.AccountCalendarSource{Provider: "gmail", AccessRole: "reader"}, "personal"},
		{gmail, models.AccountCalendarSource{Provider: "gmail", AccessRole: "writer"}, "personal-access"},
		{models.Account{}, models.AccountCalendarSource{Provider: "outlook", AccessRole: "owner"}, "ok"},
		{models.Account{}, models.AccountCalendarSource{Provider: "outlook", AccessRole: "reader"}, "owner"},
		{models.Account{}, models.AccountCalendarSource{Provider: "caldav", AccessRole: "unknown"}, "ok"},
		{models.Account{}, models.AccountCalendarSource{Provider: "caldav", AccessRole: "reader"}, "owner"},
	} {
		if got := calendarManageState(test.account, test.source); got != test.want {
			t.Fatalf("%s %+v with full access %v = %q, want %q", test.source.Provider, test.source, test.account.CalendarFullAccess, got, test.want)
		}
	}
	render := func(account models.Account, source models.AccountCalendarSource) string {
		var out bytes.Buffer
		if err := CalendarSourceManageItems(account, source).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	needs := render(gmail, models.AccountCalendarSource{ID: "s1", Name: "Familia", Provider: "gmail", AccessRole: "owner"})
	if !strings.Contains(needs, `data-calendar-source-needs-access="rename"`) || !strings.Contains(needs, `data-calendar-account-email="person@gmail.com"`) || strings.Contains(needs, "data-calendar-source-rename") {
		t.Fatalf("needs access = %s", needs)
	}
	// A Google calendar shared with the account is renamed or removed only
	// in its own list, which also needs full access.
	shared := render(gmail, models.AccountCalendarSource{ID: "s2", Name: "Holidays", Provider: "gmail", AccessRole: "reader"})
	if !strings.Contains(shared, `data-calendar-source-needs-access="rename-mine"`) || !strings.Contains(shared, `data-calendar-source-needs-access="remove"`) || strings.Contains(shared, "data-calendar-source-delete") {
		t.Fatalf("shared = %s", shared)
	}
	shared = render(full, models.AccountCalendarSource{ID: "s2", Name: "Holidays", Provider: "gmail", AccessRole: "reader"})
	if !strings.Contains(shared, `data-calendar-source-rename-mine="s2"`) || !strings.Contains(shared, `data-calendar-source-remove="s2"`) || strings.Contains(shared, "needs-access") || strings.Contains(shared, "data-calendar-source-delete") {
		t.Fatalf("shared with full access = %s", shared)
	}
	if other := render(models.Account{}, models.AccountCalendarSource{ID: "s3", Provider: "caldav", AccessRole: "reader"}); !strings.Contains(other, "Only its owner") || strings.Contains(other, "just for you") {
		t.Fatalf("CalDAV shared = %s", other)
	}
}

func TestMailSourceWarningsFollowTheLanguage(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), "es")
	warning := message.SourceWarning{Text: "Replies go to a different domain (b.example) than the one the message is from (a.example).", Key: "mail.source.warning.reply_domain", Args: []any{"reply", "b.example", "from", "a.example"}}
	if got := mailSourceWarningText(ctx, warning); got != "Las respuestas van a un dominio (b.example) distinto del que envía el mensaje (a.example)." {
		t.Fatalf("mailSourceWarningText() = %q", got)
	}
	if got := mailSourceFactLabel(ctx, message.SourceFact{Label: "From", Value: "a@a.example"}); got != "From" {
		t.Fatalf("header label = %q, want it unchanged", got)
	}
}

func TestMailCalendarSidebarPhonesSwitchFollowsMainSwitch(t *testing.T) {
	render := func(settings map[string]string) string {
		t.Helper()
		var out bytes.Buffer
		if err := mailCalendarSidebarSetting(settings).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	phonesSwitch := regexp.MustCompile(`<input[^>]*id="mail-calendar-sidebar-phones"[^>]*>`)
	phonesRow := regexp.MustCompile(`<div[^>]*data-mail-calendar-sidebar-phones-row[^>]*>`)
	disabled := regexp.MustCompile(`\sdisabled[\s/>]`)
	checked := regexp.MustCompile(`\schecked[\s/>]`)

	html := render(map[string]string{})
	if !disabled.MatchString(phonesSwitch.FindString(html)) {
		t.Fatal("the small-screen switch should be locked while the calendar sidebar is off")
	}
	if !strings.Contains(phonesRow.FindString(html), "data-disabled") {
		t.Fatal("the small-screen row should be dimmed while the calendar sidebar is off")
	}

	html = render(map[string]string{"mail_calendar_sidebar_enabled": "true", "mail_calendar_sidebar_phones": "true"})
	tag := phonesSwitch.FindString(html)
	if tag == "" {
		t.Fatal("no small-screen switch")
	}
	if disabled.MatchString(tag) || strings.Contains(phonesRow.FindString(html), "data-disabled") {
		t.Fatal("the small-screen switch should be usable while the calendar sidebar is on")
	}
	if !checked.MatchString(tag) {
		t.Fatal("the small-screen switch should show the saved choice")
	}
	if !strings.Contains(tag, `data-ui-setting-switch="mail_calendar_sidebar_phones"`) {
		t.Fatal("the small-screen switch should save mail_calendar_sidebar_phones")
	}
}

// On phones the service badges sit in a line of text, so the space between
// them is part of the layout and must stay.
func TestSettingsAccountCardSpacesServiceBadges(t *testing.T) {
	account := models.Account{ID: "acc-spaces", Name: "Alex", Email: "alex@example.com", Provider: "imap", EmailSyncEnabled: true}
	var out bytes.Buffer
	if err := SettingsAccountCard(account).Render(context.Background(), &out); err != nil {
		t.Fatalf("SettingsAccountCard.Render() error = %v", err)
	}
	page := out.String()
	for _, service := range []string{"Contacts", "Calendar"} {
		marker := `<div title="`
		at := strings.Index(page, `aria-label="`+service+` `)
		if at == -1 {
			t.Fatalf("no %s badge: %s", service, page)
		}
		start := strings.LastIndex(page[:at], marker)
		if start < 1 || page[start-1] != ' ' {
			t.Errorf("no space before the %s badge: %q", service, page[max(0, start-40):start+len(marker)])
		}
	}
}
