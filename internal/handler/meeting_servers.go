package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func (h *Handler) registerMeetingServerRoutes(handle func(pattern string, handler http.HandlerFunc)) {
	handle("POST "+views.MeetingServersPath, h.handleSaveMeetingServer)
	handle("POST "+views.MeetingServersRemovePath, h.handleRemoveMeetingServer)
}

// meetingServerFormSent is the meeting server a form sent, for someone's
// own list or a policy's.
func meetingServerFormSent(r *http.Request) views.MeetingServerForm {
	return views.MeetingServerForm{
		Replacing: strings.TrimSpace(r.PostFormValue("server")),
		Server: calendar.MeetingServer{
			Type: r.PostFormValue("type"), Name: r.PostFormValue("name"), Address: strings.TrimSpace(r.PostFormValue("address")),
			EventTitle: r.PostFormValue("event_title") != "",
		},
	}
}

// refuseMeetingServer says on form why the server it holds isn't taken. ok
// is false when err isn't about the server.
func refuseMeetingServer(ctx context.Context, form views.MeetingServerForm, err error) (refused views.MeetingServerForm, ok bool) {
	switch {
	case errors.Is(err, calendar.ErrMeetingServerName):
		form.Field, form.Error = views.MeetingServerFieldName, i18n.T(ctx, "settings.meetings.error.name", "count", i18n.Number(ctx, calendar.MaxMeetingServerNameLength))
	case errors.Is(err, calendar.ErrMeetingServerNameTaken):
		form.Field, form.Error = views.MeetingServerFieldName, i18n.T(ctx, "settings.meetings.error.name_taken")
	case errors.Is(err, calendar.ErrMeetingServerAddress):
		form.Field, form.Error = views.MeetingServerFieldAddress, i18n.T(ctx, "settings.meetings.error.address")
	case errors.Is(err, calendar.ErrMeetingServerAddressTaken):
		form.Field, form.Error = views.MeetingServerFieldAddress, i18n.T(ctx, "settings.meetings.error.address_taken")
	case errors.Is(err, errMeetingServerProvided):
		form.Field, form.Error = views.MeetingServerFieldAddress, i18n.T(ctx, "settings.meetings.error.provided")
	case errors.Is(err, calendar.ErrMeetingServersFull):
		form.Error = i18n.T(ctx, "settings.meetings.error.full", "count", i18n.Number(ctx, calendar.MaxMeetingServers))
	case errors.Is(err, calendar.ErrMeetingServerGone):
		// There's nothing left to change, so what was sent can be added.
		form.Replacing, form.Error = "", i18n.T(ctx, "settings.meetings.error.gone")
	case errors.Is(err, calendar.ErrMeetingServerType):
		form.Error = i18n.T(ctx, "server.error.invalid_form_data")
	default:
		return form, false
	}
	return form, true
}

// errMeetingServerProvided is a server someone adds that their
// administrator already gives them.
var errMeetingServerProvided = errors.New("the administrator provides this server")

// handleSaveMeetingServer adds a meeting server to someone's list, or
// changes one, and answers with the Online meetings card.
func (h *Handler) handleSaveMeetingServer(w http.ResponseWriter, r *http.Request) {
	form := meetingServerFormSent(r)
	h.changeMeetingServers(w, r, form, func(own []calendar.MeetingServer) ([]calendar.MeetingServer, error) {
		changed, err := calendar.PutMeetingServer(own, form.Replacing, form.Server)
		if err != nil {
			return nil, err
		}
		// Theirs would never show beside the administrator's. One they had
		// first can still be changed and removed once it shows again.
		provided := calendar.MeetingPreferencesFrom(r.Context()).Provided
		for _, server := range changed {
			if !slices.Contains(own, server) && slices.ContainsFunc(provided, func(other calendar.MeetingServer) bool { return other.Address == server.Address }) {
				return nil, errMeetingServerProvided
			}
		}
		return changed, nil
	})
}

// handleRemoveMeetingServer takes a meeting server off someone's list, and
// answers with the Online meetings card.
func (h *Handler) handleRemoveMeetingServer(w http.ResponseWriter, r *http.Request) {
	address := strings.TrimSpace(r.PostFormValue("server"))
	h.changeMeetingServers(w, r, views.MeetingServerForm{}, func(own []calendar.MeetingServer) ([]calendar.MeetingServer, error) {
		return calendar.RemoveMeetingServer(own, address), nil
	})
}

// meetingServerChanges lets one change to a list of meeting servers happen
// at a time: each reads the list and saves it whole.
var meetingServerChanges sync.Mutex

// changeMeetingServers saves the signed-in person's own meeting servers as
// change leaves them. form shows again, with why, when it refuses.
func (h *Handler) changeMeetingServers(w http.ResponseWriter, r *http.Request, form views.MeetingServerForm, change func(own []calendar.MeetingServer) ([]calendar.MeetingServer, error)) {
	ctx, userID := r.Context(), h.userID(r.Context())
	if meetings := calendar.MeetingPreferencesFrom(ctx); !meetings.Jitsi || !meetings.AddOwn {
		http.Error(w, i18n.T(ctx, "settings.meetings.error.not_allowed"), http.StatusForbidden)
		return
	}
	meetingServerChanges.Lock()
	err := h.withUserDB(ctx, userID, func(db *storage.DB) error {
		changed, err := change(calendar.ParseMeetingServers(db.GetUISettings(ctx, userID)[calendar.MeetingServersSetting]))
		if err != nil {
			return err
		}
		encoded, err := calendar.EncodeMeetingServers(changed)
		if err != nil {
			return err
		}
		return db.MergeUISettings(ctx, userID, map[string]string{calendar.MeetingServersSetting: encoded})
	})
	meetingServerChanges.Unlock()
	var refused *views.MeetingServerForm
	if err != nil {
		shown, ok := refuseMeetingServer(ctx, form, err)
		if !ok {
			log.Printf("save someone's meeting servers: %v", err)
			http.Error(w, i18n.T(ctx, "server.error.save_failed"), http.StatusInternalServerError)
			return
		}
		refused = &shown
	}
	forgetSavedRegional(userID)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.OnlineMeetingSettingsCard(refused).Render(h.contextWithMeetings(ctx, userID), w); err != nil {
		log.Printf("render the online meetings card: %v", err)
	}
}
