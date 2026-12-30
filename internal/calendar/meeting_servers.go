package calendar

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// MeetingServersSetting holds the meeting servers someone added, as the
// JSON EncodeMeetingServers writes. It's saved with their other settings,
// but only by the dialogs of its own that check it.
const MeetingServersSetting = "meeting_servers"

// The most meeting servers one list holds, and the longest name one has.
const (
	MaxMeetingServers          = 20
	MaxMeetingServerNameLength = 60
)

// MeetingServer is a server people hold online meetings on. Its address
// tells it from the others in a list, since that's all a meeting's link
// says about it.
type MeetingServer struct {
	// Type is the service it runs, by its MeetingService ID.
	Type string `json:"type"`
	// Name is what the person or administrator who added it calls it.
	Name    string `json:"name"`
	Address string `json:"address"`
	// EventTitle starts the names of new rooms with the event's title.
	EventTitle bool `json:"event_title"`
}

// Service is the server's service, called what the server is called.
func (server MeetingServer) Service() MeetingService {
	return MeetingService{ID: server.Type, Name: server.Name}
}

// MeetingServerTypes are the services people add servers of.
var MeetingServerTypes = []MeetingService{MeetingJitsi}

// Why a meeting server isn't taken.
var (
	ErrMeetingServerType         = errors.New("not a service people add servers of")
	ErrMeetingServerName         = errors.New("the server needs a name")
	ErrMeetingServerNameTaken    = errors.New("another server has this name")
	ErrMeetingServerAddress      = errors.New("not a meeting server's address")
	ErrMeetingServerAddressTaken = errors.New("another server has this address")
	ErrMeetingServerGone         = errors.New("the server isn't in the list any more")
	ErrMeetingServersFull        = errors.New("the list holds no more servers")
)

// cleanMeetingServer gives server back as it's saved.
func cleanMeetingServer(server MeetingServer) (MeetingServer, error) {
	if !slices.ContainsFunc(MeetingServerTypes, func(service MeetingService) bool { return service.ID == server.Type }) {
		return MeetingServer{}, ErrMeetingServerType
	}
	server.Name = strings.Join(strings.Fields(server.Name), " ")
	if server.Name == "" || utf8.RuneCountInString(server.Name) > MaxMeetingServerNameLength || strings.ContainsFunc(server.Name, unicode.IsControl) {
		return MeetingServer{}, ErrMeetingServerName
	}
	address, err := CleanJitsiServer(server.Address)
	if err != nil || address == "" {
		return MeetingServer{}, ErrMeetingServerAddress
	}
	server.Address = address
	return server, nil
}

// PutMeetingServer is servers with server added at the end, or, when
// replacing is the address of one of them, with server in its place. A name
// and an address are each in a list only once: with two servers at one
// address, nothing would say which of them a link belongs to.
func PutMeetingServer(servers []MeetingServer, replacing string, server MeetingServer) ([]MeetingServer, error) {
	server, err := cleanMeetingServer(server)
	if err != nil {
		return nil, err
	}
	at := -1
	if replacing != "" {
		if at = slices.IndexFunc(servers, func(other MeetingServer) bool { return other.Address == replacing }); at < 0 {
			return nil, ErrMeetingServerGone
		}
	} else if len(servers) >= MaxMeetingServers {
		return nil, ErrMeetingServersFull
	}
	for i, other := range servers {
		switch {
		case i == at:
		case strings.EqualFold(other.Name, server.Name):
			return nil, ErrMeetingServerNameTaken
		case other.Address == server.Address:
			return nil, ErrMeetingServerAddressTaken
		}
	}
	servers = slices.Clone(servers)
	if at < 0 {
		return append(servers, server), nil
	}
	servers[at] = server
	return servers, nil
}

// RemoveMeetingServer is servers without the one at address.
func RemoveMeetingServer(servers []MeetingServer, address string) []MeetingServer {
	return slices.DeleteFunc(slices.Clone(servers), func(server MeetingServer) bool { return server.Address == address })
}

// CheckMeetingServers gives a list back as it's saved, or says what's wrong
// with it.
func CheckMeetingServers(servers []MeetingServer) ([]MeetingServer, error) {
	checked := []MeetingServer{}
	for _, server := range servers {
		var err error
		if checked, err = PutMeetingServer(checked, "", server); err != nil {
			return nil, err
		}
	}
	return checked, nil
}

// ParseMeetingServers reads a saved list. It leaves out what isn't a
// server, since a list also comes from places that don't check it, such as
// an imported profile, and pages link to its addresses.
func ParseMeetingServers(saved string) []MeetingServer {
	var entries []MeetingServer
	if json.Unmarshal([]byte(saved), &entries) != nil {
		return nil
	}
	return addMeetingServers(nil, entries)
}

// addMeetingServers is servers with each of more that can be added.
func addMeetingServers(servers, more []MeetingServer) []MeetingServer {
	for _, server := range more {
		if with, err := PutMeetingServer(servers, "", server); err == nil {
			servers = with
		}
	}
	return servers
}

// EncodeMeetingServers writes a list as it's saved.
func EncodeMeetingServers(servers []MeetingServer) (string, error) {
	if servers == nil {
		servers = []MeetingServer{}
	}
	encoded, err := json.Marshal(servers)
	return string(encoded), err
}

// MergeMeetingServers adds the servers of an imported list to a saved one,
// both as they're saved. The servers already there stay as they are.
func MergeMeetingServers(saved, imported string) (string, error) {
	return EncodeMeetingServers(addMeetingServers(ParseMeetingServers(saved), ParseMeetingServers(imported)))
}

// MeetingPreferences are the meeting servers one person has, and what their
// policies say about them.
type MeetingPreferences struct {
	// Own are the servers they added, and Provided the administrator's.
	Own, Provided []MeetingServer
	// Jitsi: they may make meetings on Jitsi servers.
	Jitsi bool
	// AddOwn: they may add servers and make meetings on the ones they
	// added.
	AddOwn bool
}

// Known are all their servers, whether or not they may make new meetings
// on them: an event's link stays what it was when a policy changes. The
// administrator's come first, and stand for one of their own at the same
// address.
func (preferences MeetingPreferences) Known() []MeetingServer {
	known := slices.Clone(preferences.Provided)
	for _, own := range preferences.Own {
		if !slices.ContainsFunc(known, func(server MeetingServer) bool { return server.Address == own.Address }) {
			known = append(known, own)
		}
	}
	return known
}

// Offered are the servers they may make new meetings on.
func (preferences MeetingPreferences) Offered() []MeetingServer {
	switch {
	case !preferences.Jitsi:
		return nil
	case !preferences.AddOwn:
		return slices.Clone(preferences.Provided)
	}
	return preferences.Known()
}

type meetingPreferencesKey struct{}

// WithMeetingPreferences records how to read the signed-in person's meeting
// servers, which say which links are meetings on them. read is asked at
// most once, and only when a page needs them.
func WithMeetingPreferences(ctx context.Context, read func() MeetingPreferences) context.Context {
	return context.WithValue(ctx, meetingPreferencesKey{}, sync.OnceValue(read))
}

// MeetingPreferencesFrom are the meeting servers ctx records, or none.
func MeetingPreferencesFrom(ctx context.Context) MeetingPreferences {
	if read, ok := ctx.Value(meetingPreferencesKey{}).(func() MeetingPreferences); ok {
		return read()
	}
	return MeetingPreferences{}
}

// KnownMeetingServers are the servers whose links ctx's person sees as
// meetings: theirs, and the one Jitsi runs, which everyone knows. One can be
// inside another's address, so the longest addresses come first.
func KnownMeetingServers(ctx context.Context) []MeetingServer {
	known := MeetingPreferencesFrom(ctx).Known()
	if !slices.ContainsFunc(known, func(server MeetingServer) bool { return server.Address == publicJitsiServer }) {
		known = append(known, MeetingServer{Type: MeetingJitsi.ID, Name: MeetingJitsi.Name, Address: publicJitsiServer})
	}
	slices.SortStableFunc(known, func(a, b MeetingServer) int { return cmp.Compare(len(b.Address), len(a.Address)) })
	return known
}

// MeetingServerOf is the known server a room's link is on. ok is false for
// any other address.
func MeetingServerOf(ctx context.Context, link string) (server MeetingServer, ok bool) {
	value := SafeMeetingURL(link)
	parsed, err := url.Parse(value)
	if value == "" || err != nil || parsed.Scheme != "https" {
		return MeetingServer{}, false
	}
	for _, server := range KnownMeetingServers(ctx) {
		if jitsiRoomOn(server.Address, parsed) {
			return server, true
		}
	}
	return MeetingServer{}, false
}
