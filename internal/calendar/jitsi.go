package calendar

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// MaxJitsiServerLength is the longest address a Jitsi server can have, so
// a room's link always leaves room for the rest of an event's location.
const MaxJitsiServerLength = 200

// publicJitsiServer is the server Jitsi itself runs. Its links are
// recognized whichever server someone uses.
const publicJitsiServer = "https://meet.jit.si"

// CleanJitsiServer checks a Jitsi server's address and gives it back as
// it's saved: https, with no slash at its end, and with the path the
// server is under, if any. An address without https:// gets it. "" is no
// server.
func CleanJitsiServer(address string) (string, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return "", nil
	}
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	if len(address) > MaxJitsiServerLength {
		return "", errors.New("too long")
	}
	// A link ends at any of these in an event's location, so an address
	// with one could never be recognized again.
	if strings.ContainsAny(address, "<>\"'\\ \t\r\n") {
		return "", errors.New("not a web address")
	}
	parsed, err := url.Parse(address)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Hostname() == "" || parsed.Opaque != "" {
		return "", errors.New("not an https address")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(address, "#") {
		return "", errors.New("more than a server's address")
	}
	return "https://" + strings.ToLower(parsed.Host) + strings.TrimRight(parsed.EscapedPath(), "/"), nil
}

// jitsiFolders are what a Jitsi server keeps beside its rooms.
var jitsiFolders = map[string]bool{
	"static": true, "images": true, "libs": true, "css": true, "sounds": true, "fonts": true, "lang": true,
	"http-bind": true, "xmpp-websocket": true, "colibri-ws": true, "conference-request": true,
}

// jitsiFile is the name of a page or script of the server, not a room's.
var jitsiFile = regexp.MustCompile(`(?i)\.(html?|js|css|json|png|svg|ico|txt)$`)

// jitsiRoomOn reports whether link is a room on the Jitsi server at
// address. A room may be inside a group's own part of the server, one level
// down.
func jitsiRoomOn(address string, link *url.URL) bool {
	at, err := url.Parse(address)
	if err != nil || !strings.EqualFold(link.Host, at.Host) {
		return false
	}
	room, under := strings.CutPrefix(link.EscapedPath(), at.EscapedPath()+"/")
	if !under {
		return false
	}
	parts := strings.Split(strings.TrimSuffix(room, "/"), "/")
	return len(parts) <= 2 && parts[0] != "" && parts[len(parts)-1] != "" && !jitsiFolders[parts[0]] && !jitsiFile.MatchString(parts[len(parts)-1])
}

// jitsiJoinURL gives back a link to a room on one of the Jitsi servers ctx
// knows, and "" for any other address.
func jitsiJoinURL(ctx context.Context, raw string) string {
	if server, ok := MeetingServerOf(ctx, raw); !ok || server.Type != MeetingJitsi.ID {
		return ""
	}
	return SafeMeetingURL(raw)
}

// JitsiLinkIn finds the first link to a Jitsi room in text, such as an
// event's location, written as it is there, or "".
func JitsiLinkIn(ctx context.Context, text string) string {
	for _, candidate := range meetingDescriptionURL.FindAllString(text, -1) {
		candidate = strings.TrimRight(candidate, ").,;")
		if jitsiJoinURL(ctx, candidate) != "" {
			return candidate
		}
	}
	return ""
}

// EventMeetingURL is the link that joins an event's online meeting, or "".
// What the calendar itself says comes first, then a Teams or Google Meet
// link in the description, as in MeetingJoinURLWithDescription, and then a
// Jitsi room in the location or the description. Outlook saying the event
// isn't online only means it has no Teams meeting, so a Jitsi room counts.
func EventMeetingURL(ctx context.Context, raw, location, description string) string {
	if link := MeetingJoinURLWithDescription(raw, description); link != "" {
		return link
	}
	if link := JitsiLinkIn(ctx, location); link != "" {
		return jitsiJoinURL(ctx, link)
	}
	return meetingJoinURLFromDescription(description, func(link string) string { return jitsiJoinURL(ctx, link) })
}
