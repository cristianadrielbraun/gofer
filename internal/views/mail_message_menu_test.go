package views

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"golang.org/x/net/html"
)

// The reader's toolbar had a menu whose Reply and Forward did nothing, beside
// the reply bar and each message's own reply buttons. Each message has its
// own menu now; the toolbar keeps Move and Labels as buttons, which act on
// the whole conversation when the message is in one.
func TestReaderToolbarHasNoMessageMenu(t *testing.T) {
	for _, tc := range []struct {
		email      *models.Email
		move, tags string
	}{
		{&models.Email{ID: "801", FolderID: "acc-inbox", Subject: "Lunch on Friday?"}, `["openMoveDialog","801",false]`, `["openMessageLabels","801",false]`},
		{&models.Email{ID: "802", FolderID: "acc-drafts", Subject: "Lunch on Friday?", IsDraft: true}, `["openMoveDialog","802",false]`, `["openMessageLabels","802",false]`},
		{&models.Email{ID: "803", FolderID: "acc-inbox", Subject: "Lunch on Friday?", ThreadCount: 3}, `["openMoveDialog","803",true]`, `["openMessageLabels","803",true]`},
	} {
		var out bytes.Buffer
		if err := MailViewHeader(tc.email, nil).Render(context.Background(), &out); err != nil {
			t.Fatalf("MailViewHeader.Render() error = %v", err)
		}
		got := out.String()
		for _, unwanted := range []string{"lucide-ellipsis-vertical", `data-slot="dropdown-menu-content"`, "printEmail", "continueEditingDraft", ">Reply<", ">Forward<"} {
			if strings.Contains(got, unwanted) {
				t.Fatalf("toolbar of %s still has %q: %s", tc.email.ID, unwanted, got)
			}
		}
		for _, want := range []string{tc.move, tc.tags} {
			if !strings.Contains(got, html.EscapeString(want)) {
				t.Fatalf("toolbar of %s is missing %s: %s", tc.email.ID, want, got)
			}
		}
	}
	var thread bytes.Buffer
	if err := MailViewHeader(&models.Email{ID: "803", ThreadCount: 3}, nil).Render(context.Background(), &thread); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`aria-label="Move thread to…"`, `aria-label="Thread labels…"`} {
		if !strings.Contains(thread.String(), want) {
			t.Fatalf("a thread's toolbar should say it acts on the thread, missing %s", want)
		}
	}
}

func TestEachThreadMessageHasItsOwnMenu(t *testing.T) {
	email := &models.Email{ID: "902", FolderID: "acc-inbox", Subject: "Lunch on Friday?", ThreadCount: 2}
	thread := []models.ThreadItem{
		{ID: "901", FolderID: "acc-sent", Subject: "Lunch on Friday?", From: models.Contact{Name: "Alex Rivera", Email: "alex@example.com"}},
		{ID: "902", FolderID: "acc-inbox", Subject: "Re: Lunch on Friday?", From: models.Contact{Name: "Sam Lee", Email: "sam@example.com"}},
	}
	var out bytes.Buffer
	if err := MailViewThreadContent(email, thread, false).Render(context.Background(), &out); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	doc, err := html.Parse(strings.NewReader(out.String()))
	if err != nil {
		t.Fatalf("html.Parse() error = %v", err)
	}

	actions := map[string]bool{}
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			for _, a := range n.Attr {
				if a.Key == "data-on-click" {
					actions[a.Val] = true
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	for _, want := range []string{
		`["openMessageLabels","901",false,"acc-sent"]`,
		`["openMoveDialog","901",false]`,
		`["printEmail","901"]`,
		`["openMessageSource","901"]`,
		`["openMessageLabels","902",false,"acc-inbox"]`,
		`["openMoveDialog","902",false]`,
		`["printEmail","902"]`,
	} {
		if !actions[want] {
			t.Errorf("thread is missing the message action %s", want)
		}
	}
	if strings.Count(out.String(), "data-mail-message-menu") != 2 {
		t.Fatalf("want one menu per message: %s", out.String())
	}
}

// A long conversation repeats each message's menu and its three action
// tooltips. Their content waits in a template next to its trigger, so the
// page doesn't set up hundreds of menus and tooltips while it opens; only the
// triggers are in the page.
func TestThreadMessageMenusAndTooltipsWaitInTemplates(t *testing.T) {
	email := &models.Email{ID: "902", FolderID: "acc-inbox", Subject: "Lunch on Friday?", ThreadCount: 2}
	thread := []models.ThreadItem{
		{ID: "901", FolderID: "acc-sent", Subject: "Lunch on Friday?", From: models.Contact{Name: "Alex Rivera", Email: "alex@example.com"}},
		{ID: "902", FolderID: "acc-inbox", Subject: "Re: Lunch on Friday?", From: models.Contact{Name: "Sam Lee", Email: "sam@example.com"}},
	}
	var out bytes.Buffer
	if err := MailViewThreadContent(email, thread, false).Render(context.Background(), &out); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	doc, err := html.Parse(strings.NewReader(out.String()))
	if err != nil {
		t.Fatalf("html.Parse() error = %v", err)
	}
	attr := func(n *html.Node, key string) (string, bool) {
		for _, a := range n.Attr {
			if a.Key == key {
				return a.Val, true
			}
		}
		return "", false
	}
	// waiting says whether n sits in a lazy template inside a lazy scope.
	waiting := func(n *html.Node) bool {
		for p := n.Parent; p != nil; p = p.Parent {
			if _, lazy := attr(p, "data-lazy-content"); lazy && p.Data == "template" {
				for q := p.Parent; q != nil; q = q.Parent {
					if _, scope := attr(q, "data-lazy-scope"); scope {
						return true
					}
				}
			}
		}
		return false
	}
	inActions := func(n *html.Node) bool {
		for p := n.Parent; p != nil; p = p.Parent {
			if class, _ := attr(p, "class"); strings.Contains(class, "mail-view-message-actions") {
				return true
			}
		}
		return false
	}
	menus, tooltips := 0, 0
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			slot, _ := attr(n, "data-slot")
			if slot == "dropdown-menu-content" && strings.Contains(nodeText(n), "Move") {
				menus++
				if !waiting(n) {
					t.Errorf("a message's menu is in the page before it's reached")
				}
			}
			if slot == "tooltip-content" && inActions(n) {
				tooltips++
				if !waiting(n) {
					t.Errorf("a message action's tooltip is in the page before it's reached: %s", nodeText(n))
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if menus != 2 || tooltips != 6 {
		t.Fatalf("got %d menus and %d action tooltips, want 2 and 6", menus, tooltips)
	}
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// To, Cc and Bcc each get a row that shows the first recipient, name and
// address, and counts the rest. Only then does the row open, in place, to
// show them all; a lone recipient has nothing more to show.
func TestMessageRecipientsOpenOnlyWhenSomeAreHidden(t *testing.T) {
	// The word a row starts with is in a span of its own, which Express hides.
	// The checks below read the row as the other styles show it.
	word := regexp.MustCompile(`<span class="mail-view-recipient-word">([^<]*)</span>`)
	render := func(to, cc, bcc []models.Contact) string {
		t.Helper()
		email := &models.Email{ID: "1001", FolderID: "acc-inbox", Subject: "Lunch on Friday?", From: models.Contact{Name: "Alex Rivera", Email: "alex@example.com"}, To: to, CC: cc, BCC: bcc}
		var out bytes.Buffer
		if err := MailViewSender(email).Render(context.Background(), &out); err != nil {
			t.Fatalf("MailViewSender.Render() error = %v", err)
		}
		return word.ReplaceAllString(out.String(), "$1")
	}
	sam := models.Contact{Name: "Sam Lee", Email: "sam@example.com"}
	jordan := models.Contact{Name: "Jordan Park", Email: "jordan@example.com"}
	team := models.Contact{Email: "team@example.com"}
	casey := models.Contact{Name: "Casey Moore", Email: "casey@example.com"}

	lone := render([]models.Contact{sam}, []models.Contact{team}, []models.Contact{casey})
	if strings.Contains(lone, "data-mail-view-recipients") || strings.Contains(lone, "lucide-chevron-down") {
		t.Fatalf("lone recipients have nothing to open: %s", lone)
	}
	for _, row := range []string{
		`data-mail-field="to">to Sam Lee &lt;sam@example.com&gt;</div>`,
		`data-mail-field="cc">cc team@example.com</div>`,
		`data-mail-field="bcc">bcc Casey Moore &lt;casey@example.com&gt;</div>`,
	} {
		if !strings.Contains(lone, row) {
			t.Fatalf("missing the row %s: %s", row, lone)
		}
	}

	many := render([]models.Contact{sam, jordan}, []models.Contact{team}, nil)
	if strings.Count(many, "data-mail-view-recipients") != 1 {
		t.Fatalf("only the row with hidden recipients should open: %s", many)
	}
	if !strings.Contains(many, `>to Sam Lee &lt;sam@example.com&gt; and 1 more<`) {
		t.Fatalf("closed, the To row should count the rest: %s", many)
	}
	if !strings.Contains(many, `>to Sam Lee &lt;sam@example.com&gt;, Jordan Park &lt;jordan@example.com&gt;<`) {
		t.Fatalf("open, the To row should show everyone: %s", many)
	}
	if !strings.Contains(many, `>cc team@example.com</div>`) {
		t.Fatalf("Cc keeps its own row: %s", many)
	}
	if strings.Contains(many, "bcc") {
		t.Fatalf("no Bcc row without Bcc recipients: %s", many)
	}
}

// Moving a conversation takes its emails in one folder; the dialog says how
// many, and which stay where they are.
func TestMoveScopeSaysWhichEmailsMove(t *testing.T) {
	ctx := context.Background()
	accounts := []models.Account{{ID: "acc", Folders: []models.Folder{
		{ID: "in", Name: "Inbox", Role: "inbox"},
		{ID: "sent", Name: "Sent", Role: "sent"},
		{ID: "trips", Name: "Trips", Children: []models.Folder{{ID: "rome", Name: "Rome"}}},
	}}}
	for _, tc := range []struct {
		scope MailThreadScope
		want  string
	}{
		{MailThreadScope{Thread: true, FolderID: "in", Moving: 3}, "All 3 emails in this conversation will move."},
		{MailThreadScope{Thread: true, FolderID: "in", Moving: 2, Staying: []MailThreadStay{{FolderID: "sent", Count: 1}}}, "The 2 emails in Inbox will move. The one in Sent stays where it is."},
		{MailThreadScope{Thread: true, FolderID: "rome", Moving: 1, Staying: []MailThreadStay{{FolderID: "in", Count: 2}, {FolderID: "sent", Count: 1}}}, "The email in Rome will move. The 2 in Inbox stay where they are. The one in Sent stays where it is."},
		{MailThreadScope{Moving: 0}, ""},
	} {
		if got := mailMoveScopeText(ctx, tc.scope, accounts); got != tc.want {
			t.Errorf("mailMoveScopeText(%+v) = %q, want %q", tc.scope, got, tc.want)
		}
	}
}
