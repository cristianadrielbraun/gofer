package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"net/url"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// keepContentData reads what the Keep mail dialog shows of the path's
// account. An account that isn't the user's answers not found.
func (h *Handler) keepContentData(w http.ResponseWriter, r *http.Request) (views.KeepContentData, bool) {
	accountID := r.PathValue("id")
	data := views.KeepContentData{AccountID: accountID}
	if h.contentKeeper() == nil {
		http.NotFound(w, r)
		return data, false
	}
	status, err := h.contentKeeper().KeptContentStatus(r.Context(), h.userID(r.Context()), accountID)
	// Local folders keep all their mail, and contacts-and-calendar accounts
	// have none: neither has a choice to make.
	if err == nil && (status.Provider == providers.ProviderLocal || status.Provider == providers.ProviderDAV) {
		err = sql.ErrNoRows
	}
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("keep mail account=%s: %v", accountID, err)
		}
		http.NotFound(w, r)
		return data, false
	}
	data.Level, data.Estimates, data.Progress, data.Running, data.MaxBytes = status.Level, status.Estimates, status.Progress, status.Running, status.MaxBytes
	data.Opened, data.Paused = status.Opened, status.Paused
	data.MaxLevel, data.OverLimit = status.Limits.MaxLevel, status.Limits.OverLimit
	// Gmail's labels aren't folders, so it has none to choose.
	data.ChooseFolders = status.Provider != providers.ProviderGmail
	return data, true
}

// handleManageKeepContent opens the Keep mail dialog of an account, from its
// menu in Settings → Accounts.
func (h *Handler) handleManageKeepContent(w http.ResponseWriter, r *http.Request) {
	data, ok := h.keepContentData(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.KeepContentDialog(data).Render(r.Context(), w); err != nil {
		log.Printf("render keep mail dialog: %v", err)
	}
}

// handleKeepContentProgress redraws how far keeping an account's mail has
// come, which the dialog asks for while a run goes.
func (h *Handler) handleKeepContentProgress(w http.ResponseWriter, r *http.Request) {
	data, ok := h.keepContentData(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.KeepContentProgress(data).Render(r.Context(), w); err != nil {
		log.Printf("render keep mail progress: %v", err)
	}
}

// keepMailChange reads what the Keep mail dialog's form changes. The form
// always sends both choices. The level is left out while it is still the one
// in effect: that may be less than its owner chose, because of their
// policies, and their choice must stay. It reports false for a choice Gofer
// doesn't offer.
func keepMailChange(form url.Values, inEffect models.KeepContent) (storage.KeepMailChange, bool) {
	var change storage.KeepMailChange
	if form.Has("level") {
		level, ok := views.ParseKeepContentValue(form.Get("level"))
		if !ok {
			return change, false
		}
		if level != inEffect {
			change.Level = &level
		}
	}
	if form.Has("opened") {
		opened, ok := views.ParseKeepOpenedValue(form.Get("opened"))
		if !ok {
			return change, false
		}
		change.Opened = &opened
	}
	return change, true
}

// handleSetKeepContent sets how much of an account's mail is kept and how long
// opened mail stays, starts downloading or removing what that asks for, and
// redraws the dialog's form.
func (h *Handler) handleSetKeepContent(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}
	if h.contentKeeper() == nil {
		http.NotFound(w, r)
		return
	}
	accountID := r.PathValue("id")
	inEffect, _, err := h.contentKeeper().KeepLevel(r.Context(), h.userID(r.Context()), accountID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("keep mail account=%s: %v", accountID, err)
		}
		http.NotFound(w, r)
		return
	}
	change, valid := keepMailChange(r.PostForm, inEffect)
	var failure string
	if !valid {
		failure = i18n.T(r.Context(), "settings.keep_content.save_failed")
	} else if err := h.contentKeeper().SetKeepMail(r.Context(), h.userID(r.Context()), accountID, change); errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	} else if errors.Is(err, mail.ErrKeepContentNotAllowed) {
		failure = i18n.T(r.Context(), "settings.keep_content.not_allowed")
	} else if err != nil {
		if !errors.Is(err, storage.ErrKeepContentInvalid) {
			log.Printf("keep mail account=%s: save: %v", accountID, err)
		}
		failure = i18n.T(r.Context(), "settings.keep_content.save_failed")
	}
	data, ok := h.keepContentData(w, r)
	if !ok {
		return
	}
	data.Error = failure
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.KeepContentForm(data).Render(r.Context(), w); err != nil {
		log.Printf("render keep mail form: %v", err)
	}
}

// handleRetryKeepContent tries the messages of an account that couldn't be
// downloaded again now, and redraws the progress.
func (h *Handler) handleRetryKeepContent(w http.ResponseWriter, r *http.Request) {
	if h.contentKeeper() == nil {
		http.NotFound(w, r)
		return
	}
	accountID := r.PathValue("id")
	if err := h.contentKeeper().RetryKeptContent(r.Context(), h.userID(r.Context()), accountID); errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		log.Printf("keep mail account=%s: try again: %v", accountID, err)
	}
	h.handleKeepContentProgress(w, r)
}

// handleDownloadKeepContentOverLimit downloads, once, the account's mail its
// level keeps but that is over the size limit, and redraws the progress.
func (h *Handler) handleDownloadKeepContentOverLimit(w http.ResponseWriter, r *http.Request) {
	if h.contentKeeper() == nil {
		http.NotFound(w, r)
		return
	}
	accountID := r.PathValue("id")
	if err := h.contentKeeper().DownloadKeptContentOverLimit(r.Context(), h.userID(r.Context()), accountID); errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	} else if errors.Is(err, mail.ErrKeepContentOverLimitOff) {
		http.Error(w, i18n.T(r.Context(), "settings.keep_content.over_limit_not_allowed"), http.StatusForbidden)
		return
	} else if err != nil {
		log.Printf("keep mail account=%s: download over the limit: %v", accountID, err)
	}
	h.handleKeepContentProgress(w, r)
}

// keptContentJob lists a keep-mail run that downloads mail on the Jobs page,
// for whose account it is, with how much of the level's mail is kept. It
// leaves the list when it finishes cleanly, as runs follow every sync; one
// stopped by Gofer shutting down, or failing, stays a day. An administrator
// who wants less downloaded lowers "Mail kept on this server" in a policy.
func (h *Handler) keptContentJob(owner, _ string) (func(kept, wanted int), func(error)) {
	if h.jobs == nil {
		return nil, nil
	}
	id := h.jobs.start(models.AdminJobKeepMail, owner, h.adminJobUsername(context.Background(), owner), "", nil, true)
	progress := func(kept, wanted int) { h.jobs.progress(id, kept, wanted) }
	finish := func(err error) {
		switch {
		case err == nil:
			h.jobs.finish(id, models.AdminJobDone, "")
		case errors.Is(err, context.Canceled):
			h.jobs.finish(id, models.AdminJobStopped, "")
		default:
			h.jobs.finish(id, models.AdminJobFailed, err.Error())
		}
	}
	return progress, finish
}
