package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// CalendarSubscriptionsForUser reports whether the person with userID may
// subscribe to calendars, from the policies in db, the central database.
// With no userID it's the Default policy's answer.
func CalendarSubscriptionsForUser(ctx context.Context, db *storage.DB, userID string) (bool, error) {
	cache := mailCache(db)
	var effective *Effective
	var err error
	if userID = strings.TrimSpace(userID); userID == "" {
		effective, err = cache.ForInstance(ctx)
	} else {
		effective, err = cache.ForUser(ctx, userID)
	}
	if err != nil {
		return false, fmt.Errorf("work out whether someone may subscribe to calendars: %w", err)
	}
	return effective.Bool(CalendarSubscriptions), nil
}

// MeetingsForUser says which meeting servers the administrator gives the
// person with userID, and what they may do with meeting servers, from the
// policies in db, the central database. Their own servers aren't in it.
func MeetingsForUser(ctx context.Context, db *storage.DB, userID string) (calendar.MeetingPreferences, error) {
	effective, err := mailCache(db).ForUser(ctx, strings.TrimSpace(userID))
	if err != nil {
		return calendar.MeetingPreferences{}, fmt.Errorf("work out someone's meeting servers: %w", err)
	}
	provided, _ := effective.Get(MeetingServers).Value.([]calendar.MeetingServer)
	return calendar.MeetingPreferences{
		Provided: slices.Clone(provided), Jitsi: effective.Bool(Jitsi), AddOwn: effective.Bool(OwnMeetingServers),
	}, nil
}

// meetingServerList declares a list of meeting servers, none by default.
func meetingServerList(spec Spec) *Setting {
	setting := &Setting{Spec: spec, builtin: []calendar.MeetingServer{}, Max: calendar.MaxMeetingServers}
	setting.decode = func(raw json.RawMessage) (any, error) {
		var servers []calendar.MeetingServer
		if err := json.Unmarshal(raw, &servers); err != nil || servers == nil {
			return nil, invalid(spec.Key, "not a list of meeting servers")
		}
		checked, err := calendar.CheckMeetingServers(servers)
		if err != nil {
			return nil, invalid(spec.Key, "%v", err)
		}
		return checked, nil
	}
	return register(setting)
}
