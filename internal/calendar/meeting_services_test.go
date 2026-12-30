package calendar

import "testing"

func TestMeetingServiceOfNamesTheServiceOfALink(t *testing.T) {
	for link, want := range map[string]string{
		"https://teams.microsoft.com/l/meetup-join/19%3ameeting/0": "Microsoft Teams",
		"https://teams.live.com/meet/123":                          "Microsoft Teams",
		"https://meet.google.com/abc-defg-hij":                     "Google Meet",
		"https://meet.google.com/about":                            "",
		"https://meet.google.com.example.com/abc-defg-hij":         "",
		"https://meetings.example.com/lunch":                       "",
		"":                                                         "",
	} {
		service, ok := MeetingServiceOf(t.Context(), link)
		if service.Name != want || ok != (want != "") {
			t.Errorf("%q is %q, %v; want %q", link, service.Name, ok, want)
		}
	}
}
