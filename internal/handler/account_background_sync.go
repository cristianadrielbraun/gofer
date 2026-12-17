package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

const pausedBackgroundServiceInterval = 365 * 24 * time.Hour

func parseBackgroundSyncDisabled(r *http.Request) bool {
	if r.FormValue("background_sync_present") == "1" {
		v := strings.ToLower(strings.TrimSpace(r.FormValue("background_sync")))
		return v != "true" && v != "1" && v != "on"
	}
	v := strings.ToLower(strings.TrimSpace(r.FormValue("background_sync")))
	return v == "false" || v == "0" || v == "off"
}

func parseBackgroundSyncToggle(r *http.Request) (bool, bool) {
	if r.FormValue("background_sync_present") == "1" {
		v := strings.ToLower(strings.TrimSpace(r.FormValue("background_sync")))
		return v == "true" || v == "1" || v == "on", true
	}
	v := strings.ToLower(strings.TrimSpace(r.FormValue("background_sync")))
	if v == "" {
		v = strings.ToLower(strings.TrimSpace(r.FormValue("enabled")))
	}
	switch v {
	case "true", "1", "on":
		return true, true
	case "false", "0", "off":
		return false, true
	default:
		return false, false
	}
}

func addBackgroundSyncToFlow(r *http.Request, form map[string]string) {
	if parseBackgroundSyncDisabled(r) {
		form["background_sync"] = "false"
	}
}

// pauseRoutedAccountBackgroundServices parks the central contact and calendar
// schedules for a paused routed account, keeping any pending meeting-reply
// follow-up or temporary meeting-draft cleanup due on its own cadence.
func (h *Handler) pauseRoutedAccountBackgroundServices(ctx context.Context, owner, id string) {
	if h.userStorage == nil {
		return
	}
	until := time.Now().UTC().Add(pausedBackgroundServiceInterval)
	if err := h.userStorage.ParkServiceAccount(ctx, owner, id, storage.ScheduledContacts, until); err != nil && !errors.Is(err, storage.ErrAccountRoute) {
		log.Printf("background sync: park contacts %s: %v", id, err)
	}
	calendarUntil := until
	if h.userAccounts != nil {
		var hasPendingReplies bool
		_ = h.userAccounts.WithAccountForUser(ctx, owner, id, func(_ *config.AccountStore, db *storage.DB) error {
			pending, err := db.ListAccountCalendarReplyFollowups(ctx, owner, id, 1)
			hasPendingReplies = err == nil && len(pending) > 0
			return nil
		})
		if hasPendingReplies {
			calendarUntil = time.Now().UTC().Add(5 * time.Second)
		} else if candidate, err := h.userAccounts.NextCalendarMeetingCleanup(ctx, owner, id); err == nil && candidate != nil {
			calendarUntil = time.Now().UTC().Add(30 * time.Second)
		}
	}
	if err := h.userStorage.ParkServiceAccount(ctx, owner, id, storage.ScheduledCalendar, calendarUntil); err != nil && !errors.Is(err, storage.ErrAccountRoute) {
		log.Printf("background sync: park calendar %s: %v", id, err)
	}
}

func (h *Handler) applyAccountBackgroundSync(ctx context.Context, owner, id string, enabled bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if h.userIMAP != nil {
		if enabled {
			if err := h.userIMAP.ResumeBackgroundSync(ctx, owner, id); err != nil && !errors.Is(err, storage.ErrAccountRoute) {
				log.Printf("background sync: resume mail %s: %v", id, err)
			}
			if err := h.WakeUserContactAccount(ctx, owner, id); err != nil && !errors.Is(err, storage.ErrAccountRoute) {
				log.Printf("background sync: wake contacts %s: %v", id, err)
			}
			if err := h.WakeUserCalendarAccount(ctx, owner, id); err != nil && !errors.Is(err, storage.ErrAccountRoute) {
				log.Printf("background sync: wake calendar %s: %v", id, err)
			}
		} else {
			if err := h.userIMAP.PauseBackgroundSync(ctx, owner, id); err != nil && !errors.Is(err, storage.ErrAccountRoute) {
				log.Printf("background sync: pause mail %s: %v", id, err)
			}
			h.pauseRoutedAccountBackgroundServices(ctx, owner, id)
		}
		return
	}
	if enabled {
		if h.syncer != nil {
			h.syncer.ResumeBackgroundSync(context.Background(), id)
		}
		go func() {
			bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if _, err := h.syncBackgroundContactAccount(bg, id); err != nil && !errors.Is(err, errContactSyncAlreadyRunning) {
				log.Printf("background sync: contacts %s: %v", id, err)
			}
		}()
	} else {
		h.cancelQueuedContactPush(id)
		if h.syncer != nil {
			h.syncer.PauseBackgroundSync(id)
		}
	}
}

func (h *Handler) renderSettingsAccountsSection(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	owner := h.userID(ctx)
	var accounts []models.Account
	err := h.withUserDB(ctx, owner, func(db *storage.DB) error {
		var err error
		accounts, err = db.GetAccountsIncludingDeleting(ctx, owner)
		return err
	})
	if err != nil {
		log.Printf("settings accounts section: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html")
	h.markOutlookMailAccess(ctx, owner, accounts)
	ctx = views.ContextWithAccountAdding(ctx, h.accountAdding(ctx, owner, accounts))
	_ = views.SettingsAccountsTab(accounts).Render(ctx, w)
}

func (h *Handler) handleSaveAccountBackgroundSync(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}
	enabled, ok := parseBackgroundSyncToggle(r)
	if !ok {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_enabled_value"), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	owner := h.userID(ctx)
	accountID := strings.TrimSpace(r.PathValue("id"))
	if accountID == "" {
		http.NotFound(w, r)
		return
	}
	var err error
	if h.userAccounts != nil {
		err = h.userAccounts.WithAccountForUser(ctx, owner, accountID, func(_ *config.AccountStore, db *storage.DB) error {
			return db.SetAccountBackgroundSyncEnabled(ctx, owner, accountID, enabled)
		})
	} else {
		err = h.db.SetAccountBackgroundSyncEnabled(ctx, owner, accountID, enabled)
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, storage.ErrAccountRoute) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	h.applyAccountBackgroundSync(ctx, owner, accountID, enabled)
	if r.FormValue("inline") == "1" {
		w.Header().Set("HX-Trigger", `{"accountBackgroundSyncSaved":true}`)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	h.renderSettingsAccountsSection(w, r)
}
