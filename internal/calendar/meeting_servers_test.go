package calendar

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func jitsiServer(name, address string) MeetingServer {
	return MeetingServer{Type: MeetingJitsi.ID, Name: name, Address: address}
}

func TestPutMeetingServerAddsAndChangesServers(t *testing.T) {
	servers, err := PutMeetingServer(nil, "", jitsiServer("  Work   calls ", "Meet.Example.com/"))
	if want := []MeetingServer{jitsiServer("Work calls", "https://meet.example.com")}; err != nil || !slices.Equal(servers, want) {
		t.Fatalf("added = %+v, %v", servers, err)
	}
	if servers, err = PutMeetingServer(servers, "", jitsiServer("Choir", "https://calls.example.org")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, replacing string
		server          MeetingServer
		want            []MeetingServer
		err             error
	}{
		{name: "rename", replacing: "https://meet.example.com", server: jitsiServer("Office", "https://meet.example.com"),
			want: []MeetingServer{jitsiServer("Office", "https://meet.example.com"), jitsiServer("Choir", "https://calls.example.org")}},
		{name: "only the case of its name", replacing: "https://meet.example.com", server: jitsiServer("WORK CALLS", "https://meet.example.com"),
			want: []MeetingServer{jitsiServer("WORK CALLS", "https://meet.example.com"), jitsiServer("Choir", "https://calls.example.org")}},
		{name: "move", replacing: "https://calls.example.org", server: jitsiServer("Choir", "https://sing.example.org"),
			want: []MeetingServer{jitsiServer("Work calls", "https://meet.example.com"), jitsiServer("Choir", "https://sing.example.org")}},
		{name: "taken name", server: jitsiServer("choir", "https://new.example.com"), err: ErrMeetingServerNameTaken},
		{name: "taken address", server: jitsiServer("New", "MEET.example.com"), err: ErrMeetingServerAddressTaken},
		{name: "rename to a taken name", replacing: "https://meet.example.com", server: jitsiServer("Choir", "https://meet.example.com"), err: ErrMeetingServerNameTaken},
		{name: "move to a taken address", replacing: "https://meet.example.com", server: jitsiServer("Work calls", "https://calls.example.org"), err: ErrMeetingServerAddressTaken},
		{name: "one that's gone", replacing: "https://old.example.com", server: jitsiServer("Old", "https://old.example.com"), err: ErrMeetingServerGone},
		{name: "no name", server: jitsiServer(" ", "https://new.example.com"), err: ErrMeetingServerName},
		{name: "long name", server: jitsiServer(strings.Repeat("ñ", MaxMeetingServerNameLength+1), "https://new.example.com"), err: ErrMeetingServerName},
		{name: "no address", server: jitsiServer("New", ""), err: ErrMeetingServerAddress},
		{name: "http address", server: jitsiServer("New", "http://new.example.com"), err: ErrMeetingServerAddress},
		{name: "another service", server: MeetingServer{Type: "other", Name: "New", Address: "https://new.example.com"}, err: ErrMeetingServerType},
	} {
		before := slices.Clone(servers)
		got, err := PutMeetingServer(servers, tc.replacing, tc.server)
		if !errors.Is(err, tc.err) || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %+v, %v", tc.name, got, err)
		}
		if !slices.Equal(servers, before) {
			t.Fatalf("%s changed the list it was given: %+v", tc.name, servers)
		}
	}
	if left := RemoveMeetingServer(servers, "https://meet.example.com"); !slices.Equal(left, []MeetingServer{jitsiServer("Choir", "https://calls.example.org")}) {
		t.Errorf("after removing one: %+v", left)
	}
}

func TestAFullListOfMeetingServersTakesOnlyChanges(t *testing.T) {
	var servers []MeetingServer
	for i := range MaxMeetingServers {
		servers = append(servers, jitsiServer("Server "+strconv.Itoa(i), "https://meet"+strconv.Itoa(i)+".example.com"))
	}
	if _, err := PutMeetingServer(servers, "", jitsiServer("One more", "https://more.example.com")); !errors.Is(err, ErrMeetingServersFull) {
		t.Fatalf("one more = %v", err)
	}
	if _, err := PutMeetingServer(servers, servers[3].Address, jitsiServer("Renamed", servers[3].Address)); err != nil {
		t.Fatalf("a change = %v", err)
	}
}

// A saved list can come from an imported profile, so what isn't a server is
// left out before a page links to it.
func TestParseMeetingServersLeavesOutWhatIsNotAServer(t *testing.T) {
	servers := []MeetingServer{{Type: MeetingJitsi.ID, Name: "Work", Address: "https://meet.example.com", EventTitle: true}, jitsiServer("Choir", "https://calls.example.org")}
	saved, err := EncodeMeetingServers(servers)
	if err != nil || !slices.Equal(ParseMeetingServers(saved), servers) {
		t.Fatalf("%s reads back as %+v, %v", saved, ParseMeetingServers(saved), err)
	}
	got := ParseMeetingServers(`[{"type":"jitsi","name":"Bad","address":"javascript:alert(1)"},{"type":"jitsi","name":"Work","address":"meet.example.com"},{"type":"jitsi","name":"Again","address":"https://meet.example.com"}]`)
	if !slices.Equal(got, []MeetingServer{jitsiServer("Work", "https://meet.example.com")}) {
		t.Errorf("a list with other things in it = %+v", got)
	}
	for _, saved := range []string{"", "null", "{}", "https://meet.example.com"} {
		if got := ParseMeetingServers(saved); len(got) != 0 {
			t.Errorf("%q = %+v", saved, got)
		}
	}
	if encoded, err := EncodeMeetingServers(nil); err != nil || encoded != "[]" {
		t.Errorf("no servers are saved as %q, %v", encoded, err)
	}
}

func TestMergeMeetingServersKeepsTheOnesAlreadyThere(t *testing.T) {
	merged, err := MergeMeetingServers(`[{"type":"jitsi","name":"Work","address":"https://meet.example.com"}]`,
		`[{"type":"jitsi","name":"Office","address":"https://meet.example.com"},{"type":"jitsi","name":"Choir","address":"https://calls.example.org"}]`)
	if got := ParseMeetingServers(merged); err != nil || !slices.Equal(got, []MeetingServer{jitsiServer("Work", "https://meet.example.com"), jitsiServer("Choir", "https://calls.example.org")}) {
		t.Fatalf("merged = %s, %v", merged, err)
	}
}

func TestPoliciesChooseTheOfferedMeetingServers(t *testing.T) {
	own, office := jitsiServer("Mine", "https://calls.example.org"), jitsiServer("Office", "https://meet.example.com")
	mineOfOffice := jitsiServer("Old office", "https://meet.example.com")
	for _, tc := range []struct {
		name           string
		preferences    MeetingPreferences
		offered, known []MeetingServer
	}{
		{"both", MeetingPreferences{Own: []MeetingServer{own}, Provided: []MeetingServer{office}, Jitsi: true, AddOwn: true}, []MeetingServer{office, own}, []MeetingServer{office, own}},
		{"the same server twice", MeetingPreferences{Own: []MeetingServer{mineOfOffice, own}, Provided: []MeetingServer{office}, Jitsi: true, AddOwn: true}, []MeetingServer{office, own}, []MeetingServer{office, own}},
		{"own ones not allowed", MeetingPreferences{Own: []MeetingServer{own}, Provided: []MeetingServer{office}, Jitsi: true}, []MeetingServer{office}, []MeetingServer{office, own}},
		{"Jitsi not allowed", MeetingPreferences{Own: []MeetingServer{own}, Provided: []MeetingServer{office}, AddOwn: true}, nil, []MeetingServer{office, own}},
	} {
		if got := tc.preferences.Offered(); !slices.Equal(got, tc.offered) {
			t.Errorf("%s: offered %+v", tc.name, got)
		}
		if got := tc.preferences.Known(); !slices.Equal(got, tc.known) {
			t.Errorf("%s: known %+v", tc.name, got)
		}
	}
}

func TestARoomIsNamedAfterItsServer(t *testing.T) {
	ctx := withServers(t, jitsiServer("Everyone", "https://example.com"), jitsiServer("Choir", "https://example.com/choir"))
	for link, want := range map[string]string{
		"https://example.com/lunch":       "Everyone",
		"https://example.com/choir/lunch": "Choir",
		"https://meet.jit.si/lunch":       "Jitsi",
		"https://example.org/lunch":       "",
	} {
		if service, _ := MeetingServiceOf(ctx, link); service.Name != want {
			t.Errorf("%q is on %q, want %q", link, service.Name, want)
		}
	}
	if service, _ := MeetingServiceOf(withServers(t, jitsiServer("Public one", "https://meet.jit.si")), "https://meet.jit.si/lunch"); service.Name != "Public one" {
		t.Errorf("a renamed public server is called %q", service.Name)
	}
	reads := 0
	lazy := WithMeetingPreferences(t.Context(), func() MeetingPreferences { reads++; return MeetingPreferences{} })
	if reads != 0 {
		t.Error("the servers are read before anything needs them")
	}
	MeetingPreferencesFrom(lazy)
	if MeetingPreferencesFrom(lazy); reads != 1 {
		t.Errorf("the servers are read %d times", reads)
	}
}
