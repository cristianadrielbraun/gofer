package handler

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	ical "github.com/emersion/go-ical"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

var (
	errCalendarAttachmentInvitation = errors.New("calendar attachment is a scheduling message")
	errCalendarAttachmentTooLarge   = errors.New("calendar attachment is too large")
)

func calendarAttachmentSchedules(cal *ical.Calendar) bool {
	for _, method := range cal.Props["METHOD"] {
		if !strings.EqualFold(strings.TrimSpace(method.Value), "PUBLISH") {
			return true
		}
	}
	return len(cal.Props["METHOD"]) > 1
}

func (h *Handler) readCalendarAttachment(ctx context.Context, owner string, id int64) (*storage.AttachmentFetchInfo, []byte, error) {
	var info *storage.AttachmentFetchInfo
	if err := h.withUserDB(ctx, owner, func(db *storage.DB) error {
		var err error
		info, err = db.GetAttachmentFetchInfoForUser(ctx, id, owner)
		return err
	}); err != nil {
		return nil, nil, err
	}
	if info == nil || !message.IsCalendarAttachment(info.Filename, info.ContentType) {
		return nil, nil, sql.ErrNoRows
	}
	if info.SizeBytes > calendarImportMaxSize {
		return nil, nil, errCalendarAttachmentTooLarge
	}
	var file *os.File
	var err error
	if h.userStorage == nil {
		path, storageErr := h.ensureAttachmentStorage(ctx, info)
		if storageErr != nil {
			return nil, nil, storageErr
		}
		file, err = os.Open(path)
	} else {
		file, err = h.openStoredUserAttachment(ctx, owner, info)
		if h.userIMAP != nil && (errors.Is(err, sql.ErrNoRows) || errors.Is(err, os.ErrNotExist)) {
			info, err = h.userIMAP.EnsureAttachment(ctx, owner, id)
			if err == nil {
				file, err = h.openStoredUserAttachment(ctx, owner, info)
			}
		}
	}
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, calendarImportMaxSize+1))
	if err == nil && len(data) > calendarImportMaxSize {
		err = errCalendarAttachmentTooLarge
	}
	return info, data, err
}

func (h *Handler) handleCalendarAttachmentImport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	sourceID := strings.TrimSpace(r.URL.Query().Get("source"))
	if r.Method == http.MethodPost && sourceID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.choose_a_calendar_to_import_into"), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	owner := h.userID(ctx)
	info, data, err := h.readCalendarAttachment(ctx, owner, id)
	cancel()
	if errors.Is(err, errCalendarAttachmentTooLarge) {
		http.Error(w, i18n.T(r.Context(), "server.error.the_file_is_larger_than_10_mb"), http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}

	resources, err := parseCalendarImportResources(data, true)
	if errors.Is(err, errCalendarAttachmentInvitation) {
		http.Error(w, i18n.T(r.Context(), "calendar.import.attachment_invitation"), http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodPost {
		h.importIntoCalendarSource(w, r, sourceID, resources, false)
		return
	}

	var accounts []models.Account
	err = h.withUserDB(r.Context(), owner, func(db *storage.DB) error {
		var err error
		accounts, err = db.GetAccounts(r.Context(), owner)
		return err
	})
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.msg.could_not_load_configured_calendars"), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.CalendarAttachmentImportDialog(accounts, strconv.FormatInt(id, 10), info.Filename).Render(r.Context(), w)
}
