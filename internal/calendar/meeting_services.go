package calendar

import "context"

// MeetingService is a service people hold online meetings with. ID names it
// in forms and settings, and Name is what people call it, the same in every
// language.
type MeetingService struct {
	ID, Name string
	// joinURL gives back an address that joins one of the service's
	// meetings, and "" for any other. It's nil for a service on servers
	// people add, whose links MeetingServerOf knows.
	joinURL func(raw string) string
}

// The online meeting services Gofer knows. A new one goes here and in
// meetingServices, or in MeetingServerTypes when people add its servers,
// with its logo in views.MeetingServiceIcon.
var (
	MeetingTeams      = MeetingService{ID: "teams", Name: "Microsoft Teams", joinURL: TeamsJoinURL}
	MeetingGoogleMeet = MeetingService{ID: "google-meet", Name: "Google Meet", joinURL: GoogleMeetJoinURL}
	MeetingJitsi      = MeetingService{ID: "jitsi", Name: "Jitsi"}
)

var meetingServices = []MeetingService{MeetingTeams, MeetingGoogleMeet}

// MeetingServiceOf is the service whose meeting link joins, or for a
// meeting on one of the person's servers (WithMeetingPreferences), the
// server's service under the name the server was given. ok is false for a
// link of a service Gofer doesn't know.
func MeetingServiceOf(ctx context.Context, link string) (service MeetingService, ok bool) {
	if server, ok := MeetingServerOf(ctx, link); ok {
		return server.Service(), true
	}
	for _, service := range meetingServices {
		if service.joinURL(link) != "" {
			return service, true
		}
	}
	return MeetingService{}, false
}
