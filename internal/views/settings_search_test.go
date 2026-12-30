package views

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/googlefonts"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// settingsSearchUnlisted are the titles on the Settings pages that search
// leaves out, with why.
var settingsSearchUnlisted = map[string]string{
	"accounts/settings.accounts.title":              "the section's only card, with its name",
	"rules/rules.title":                             "the section's only card, with its name",
	"regional/settings.regional.card.title":         "the section's only card, with its name",
	"advanced/settings.advanced.title":              "a card with the section's name",
	"advanced/settings.meetings.servers":            "the only part of Online meetings",
	"advanced/settings.notifications.title_field":   "part of Mail notification appearance",
	"advanced/settings.notifications.content_field": "part of Mail notification appearance",
	"advanced/settings.notifications.icon_field":    "part of Mail notification appearance",
	"contacts/settings.contacts.senders":            "one of the Discovery sources",
	"contacts/settings.contacts.recipients":         "one of the Discovery sources",
	"export-import/transfer.profile.heading":        "a card named by its rows, Export profile and Import profile",
	"export-import/transfer.mail.heading":           "a card named by its rows, Export mail and the others",
}

func settingsSearchTestContext() context.Context {
	return calendar.WithMeetingPreferences(context.Background(), func() calendar.MeetingPreferences {
		return calendar.MeetingPreferences{Jitsi: true, AddOwn: true}
	})
}

// settingsSearchPages renders every Settings page with all its parts.
func settingsSearchPages() map[string][]templ.Component {
	accounts := []models.Account{{ID: "alex", Name: "Alex", Email: "alex@example.com", Provider: "imap"}}
	status := models.AccountSyncStatus{AccountID: "alex", AccountName: "Alex", AccountEmail: "alex@example.com", Provider: "imap"}
	sync := models.SyncSettings{SyncIntervalMinutes: 5, Accounts: []models.AccountSyncStatus{status}}
	pages := map[string][]templ.Component{}
	for _, section := range []string{"accounts", "sync", "rules", "contacts", "appearance", "regional", "compose-display", "advanced", "export-import", "about"} {
		pages[section] = []templ.Component{SettingsPage(accounts, sync, section, map[string]string{}, nil)}
	}
	pages["sync"] = append(pages["sync"], UnifiedTagSettings([]models.Label{{ID: "work", Name: "Work"}}, map[string]string{}))
	pages["contacts"] = append(pages["contacts"], SettingsSuppressedContacts(nil, 0))
	pages["advanced"] = append(pages["advanced"], MCPSettingsPanel(MCPSettingsData{Enabled: true}))
	owner := models.MailSecurityAdminData{}
	pages["security"] = []templ.Component{
		PasswordSecuritySettings(PasswordSecurityData{RemoteImages: "ask", MailSecurity: &owner, OwnProxies: &models.MailSecurityAdminData{OwnProxies: true}}),
		OpenSecuritySettings(map[string]string{}, owner),
	}
	return pages
}

func settingsSearchAttr(node *html.Node, name string) (string, bool) {
	for _, attr := range node.Attr {
		if attr.Key == name {
			return attr.Val, true
		}
	}
	return "", false
}

func settingsSearchText(node *html.Node) string {
	if node.Type == html.TextNode {
		return node.Data
	}
	var out strings.Builder
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		out.WriteString(settingsSearchText(child))
	}
	return strings.Join(strings.Fields(out.String()), " ")
}

// settingsSearchTitles gives the titles of the settings and cards on a
// page, each with the anchor of the row or card it's in.
func settingsSearchTitles(t *testing.T, ctx context.Context, page templ.Component) (titles map[string]string, anchors []string) {
	t.Helper()
	var out bytes.Buffer
	if err := page.Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	root, err := html.Parse(&out)
	if err != nil {
		t.Fatal(err)
	}
	titles = map[string]string{}
	var walk func(node *html.Node, anchor string, inRow bool)
	walk = func(node *html.Node, anchor string, inRow bool) {
		if node.Type == html.ElementNode {
			// Dialogs and menus open from a setting, which is listed.
			if slot, _ := settingsSearchAttr(node, "data-slot"); node.Data == "template" || strings.HasSuffix(slot, "-content") && slot != "tabs-content" {
				return
			}
			// The person's own folders and tags aren't settings.
			_, folders := settingsSearchAttr(node, "data-unified-folder-list")
			if _, tags := settingsSearchAttr(node, "data-unified-tag-order-list"); folders || tags {
				return
			}
			if own, ok := settingsSearchAttr(node, "data-setting-anchor"); ok {
				anchor = own
				anchors = append(anchors, own)
			}
			class, _ := settingsSearchAttr(node, "class")
			inRow = inRow || slices.Contains(strings.Fields(class), "settings-row")
			id, _ := settingsSearchAttr(node, "id")
			if node.Data == "h3" || node.Data == "h4" || node.Data == "span" && strings.HasSuffix(id, "-label") || node.Data == "label" && inRow && strings.Contains(class, "text-foreground") {
				titles[settingsSearchText(node)] = anchor
				return
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child, anchor, inRow)
		}
	}
	walk(root, "", false)
	return titles, anchors
}

// A setting added to a page without an entry, or an entry whose setting is
// gone, fails here.
func TestSettingsSearchFindsEverySetting(t *testing.T) {
	t.Setenv(googlefonts.EnvVar, "true")
	ctx := settingsSearchTestContext()
	unlisted := map[string]bool{}
	for key := range settingsSearchUnlisted {
		section, title, _ := strings.Cut(key, "/")
		unlisted[section+"/"+i18n.T(ctx, title)] = true
	}
	listed := map[string]string{}
	for _, entry := range settingsSearchEntries {
		listed[entry.section+"/"+i18n.T(ctx, entry.title)+"/"+entry.anchor] = entry.anchor
	}
	found := map[string][]string{}
	for section, pages := range settingsSearchPages() {
		for _, page := range pages {
			titles, anchors := settingsSearchTitles(t, ctx, page)
			found[section] = append(found[section], anchors...)
			for title, anchor := range titles {
				if unlisted[section+"/"+title] {
					continue
				}
				if _, ok := listed[section+"/"+title+"/"+anchor]; !ok || anchor == "" {
					t.Errorf("%s: %q (data-setting-anchor %q) has no entry in settingsSearchEntries", section, title, anchor)
				}
			}
		}
	}
	for _, entry := range settingsSearchEntries {
		if entry.anchor != "" && !slices.Contains(found[entry.section], entry.anchor) {
			t.Errorf("%s: no setting on the page has data-setting-anchor %q", entry.section, entry.anchor)
		}
	}
}

func TestSettingsSearchTextIsTranslated(t *testing.T) {
	t.Setenv(googlefonts.EnvVar, "true")
	for _, entry := range settingsSearchEntries {
		keys := []string{entry.title}
		if entry.description != "" {
			keys = append(keys, entry.description)
		}
		if entry.card != "" {
			keys = append(keys, entry.card)
		}
		if entry.words {
			keys = append(keys, settingsSearchWordsKey(entry))
		}
		for _, key := range keys {
			if text := i18n.T(context.Background(), key); text == key || text == "" {
				t.Errorf("%s/%s: %s has no text", entry.section, entry.anchor, key)
			}
		}
	}
	var out bytes.Buffer
	if err := SettingsSearchResults(SettingsSearchScope{}).Render(i18n.WithLocale(settingsSearchTestContext(), "es"), &out); err != nil {
		t.Fatal(err)
	}
	if page := out.String(); !strings.Contains(page, ">Idioma</span>") || !strings.Contains(page, "Idioma y región") || !strings.Contains(page, "modo oscuro") {
		t.Error("the results aren't in the reader's language")
	}
}

func TestSettingsSearchLeavesOutWhatThePersonDoesntHave(t *testing.T) {
	has := func(ctx context.Context, scope SettingsSearchScope) func(anchor string) bool {
		var anchors []string
		for _, result := range settingsSearchResults(ctx, scope) {
			anchors = append(anchors, result.Section+"#"+result.Anchor)
		}
		return func(anchor string) bool { return slices.Contains(anchors, anchor) }
	}
	t.Setenv(googlefonts.EnvVar, "")
	managed := has(context.Background(), SettingsSearchScope{SignIn: true})
	open := has(settingsSearchTestContext(), SettingsSearchScope{OwnerMailSecurity: true})
	proxies := has(context.Background(), SettingsSearchScope{SignIn: true, OwnProxies: true})
	for _, test := range []struct {
		name      string
		got, want bool
	}{
		{"managed: sessions", managed("security#sessions"), true},
		{"managed: mail security", managed("security#mail-security"), false},
		{"managed: own proxies", managed("security#own-proxies"), false},
		{"managed: own proxies allowed", proxies("security#own-proxies"), true},
		{"no meeting services: online meetings", managed("advanced#online-meetings"), false},
		{"Google Fonts off: fonts", managed("appearance#fonts"), false},
		{"open: online meetings", open("advanced#online-meetings"), true},
		{"open: sessions", open("security#sessions"), false},
		{"open: mail security", open("security#mail-security"), true},
		{"open: remote images", open("security#remote-images"), true},
		{"everyone: the Security section", open("security#") && managed("security#"), true},
	} {
		if test.got != test.want {
			t.Errorf("%s: listed %v, want %v", test.name, test.got, test.want)
		}
	}
}
