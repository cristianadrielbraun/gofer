package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// davGroupHomesServer is a CalDAV and CardDAV server where alex belongs to
// two groups, so the principal names three homes for calendars and three
// for address books. The second group's home can't be listed.
type davGroupHomesServer struct {
	mu   sync.Mutex
	made []string
}

func (s *davGroupHomesServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "MKCALENDAR" || r.Method == "MKCOL" {
		s.mu.Lock()
		s.made = append(s.made, r.URL.Path)
		s.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		return
	}
	collection := func(href, name, kind string) string {
		return `<d:response><d:href>` + href + `</d:href><d:propstat><d:prop><d:displayname>` + name + `</d:displayname><d:resourcetype><d:collection/>` + kind + `</d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
	}
	homes := `<d:href>/dav/alex/</d:href><d:href>/dav/group_1/</d:href><d:href>/dav/group_2/</d:href><d:href>/dav/group_3/</d:href>`
	var body string
	switch r.URL.Path {
	case "/.well-known/caldav", "/.well-known/carddav":
		body = `<d:response><d:href>` + r.URL.Path + `</d:href><d:propstat><d:prop><d:current-user-principal><d:href>/principals/alex/</d:href></d:current-user-principal></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
	case "/principals/alex/":
		body = `<d:response><d:href>/principals/alex/</d:href><d:propstat><d:prop><c:calendar-home-set>` + homes + `</c:calendar-home-set><card:addressbook-home-set>` + homes + `</card:addressbook-home-set></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
	case "/dav/alex/":
		body = collection("/dav/alex/personal/", "Personal", `<c:calendar/>`) + collection("/dav/alex/contacts/", "Contacts", `<card:addressbook/>`)
	case "/dav/group_1/":
		body = collection("/dav/group_1/team/", "Team", `<c:calendar/>`) + collection("/dav/group_1/team-contacts/", "Team contacts", `<card:addressbook/>`)
	case "/dav/group_3/":
		body = collection("/dav/group_3/projects/", "Projects", `<c:calendar/>`) + collection("/dav/group_3/suppliers/", "Suppliers", `<card:addressbook/>`)
	default:
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusMultiStatus)
	fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:card="urn:ietf:params:xml:ns:carddav">`+body+`</d:multistatus>`)
}

// A server can name several calendar homes, such as the user's own and one
// for each group they belong to. Every home's calendars are listed, with
// only the first one selected, and a new calendar goes in the first home.
func TestCalDAVDiscoveryListsEveryCalendarHome(t *testing.T) {
	dav := &davGroupHomesServer{}
	server := httptest.NewServer(dav)
	defer server.Close()
	allowLocalDAVServers(t)

	calendars, err := discoverCalDAVCalendars(davTestContext(t), server.URL, "alex", "synthetic-pass", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, calendar := range calendars {
		names = append(names, calendar.Name)
		if calendar.IsSelected != (calendar.Name == "Personal") || calendar.IsPrimary != (calendar.Name == "Personal") {
			t.Errorf("%s: primary %v, selected %v; want only Personal", calendar.Name, calendar.IsPrimary, calendar.IsSelected)
		}
	}
	if got := strings.Join(names, ","); got != "Personal,Team,Projects" {
		t.Fatalf("calendars = %s, want Personal,Team,Projects", got)
	}

	if _, err := discoverCalDAVCalendars(davTestContext(t), server.URL, "alex", "synthetic-pass", "", "", &davCreate{Name: "Lunch plans"}); err != nil {
		t.Fatal(err)
	}
	if len(dav.made) != 1 || !strings.HasPrefix(dav.made[0], "/dav/alex/") {
		t.Fatalf("made %v, want one calendar in /dav/alex/", dav.made)
	}
}

// The same goes for address books: every home's are listed, and a new one
// goes in the first home.
func TestCardDAVDiscoveryListsEveryAddressBookHome(t *testing.T) {
	dav := &davGroupHomesServer{}
	server := httptest.NewServer(dav)
	defer server.Close()
	allowLocalDAVServers(t)

	books, err := discoverCardDAVAddressBooks(davTestContext(t), server.URL, "alex", "synthetic-pass")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, book := range books {
		names = append(names, book.Name)
	}
	if got := strings.Join(names, ","); got != "Contacts,Team contacts,Suppliers" {
		t.Fatalf("address books = %s, want Contacts,Team contacts,Suppliers", got)
	}

	create := &davCreate{Name: "Neighbours"}
	books, err = discoverCardDAVAddressBooksCandidates(davTestContext(t), []string{server.URL}, "alex", "synthetic-pass", nil, false, create)
	if err != nil {
		t.Fatal(err)
	}
	if len(dav.made) != 1 || !strings.HasPrefix(dav.made[0], "/dav/alex/") {
		t.Fatalf("made %v, want one address book in /dav/alex/", dav.made)
	}
	if !slices.ContainsFunc(books, func(book models.ContactAddressBook) bool { return book.Name == "Suppliers" }) {
		t.Fatalf("after creating, address books = %+v, want the groups' too", books)
	}
}

// Renaming or deleting an address book goes to the home it lies in.
func TestDAVHomeHoldingFindsTheTargetsHome(t *testing.T) {
	homes := []string{"https://dav.example.com/dav/alex/", "https://dav.example.com/dav/group_1/"}
	if got := davHomeHolding(homes, "/dav/group_1/team-contacts/"); got != homes[1] {
		t.Fatalf("home = %s, want %s", got, homes[1])
	}
	if got := davHomeHolding(homes, "https://dav.example.com/elsewhere/"); got != homes[0] {
		t.Fatalf("home for an unknown book = %s, want the first", got)
	}
}
