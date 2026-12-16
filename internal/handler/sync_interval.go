package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// syncMinutes is how many minutes apart owner's accounts are checked when
// they chose chosen: at least their policies' minimum. If the policies
// can't be read, it's chosen, logged, so syncing doesn't stop.
func (h *Handler) syncMinutes(ctx context.Context, owner string, chosen int) int {
	minutes, err := policy.SyncIntervalForUser(ctx, h.mailAllowlistDB(), owner, chosen)
	if err != nil {
		log.Printf("check the minimum sync interval: %v", err)
	}
	return minutes
}

// applySyncMinimum shows the Sync tab with owner's policies' minimum: the
// interval as it's checked, and the shorter choices turned off.
func (h *Handler) applySyncMinimum(ctx context.Context, owner string, settings *models.SyncSettings) {
	minimum, err := policy.MinSyncIntervalForUser(ctx, h.mailAllowlistDB(), owner)
	if err != nil {
		log.Printf("check the minimum sync interval: %v", err)
		return
	}
	settings.MinSyncIntervalMinutes = minimum
	settings.SyncIntervalMinutes = max(settings.SyncIntervalMinutes, minimum)
}

// mcpCheckSyncInterval refuses an AI client's interval as Settings does: one
// over a day, one shorter than the minimum owner's policies set, or any
// when the policies can't be read.
func (h *Handler) mcpCheckSyncInterval(ctx context.Context, owner string, minutes int) error {
	if minutes > 1440 {
		return errors.New("sync_interval_minutes is at most 1440")
	}
	minimum, err := policy.MinSyncIntervalForUser(ctx, h.mailAllowlistDB(), owner)
	if err != nil {
		log.Printf("check the minimum sync interval: %v", err)
		return errors.New("the sync interval can't be changed right now: the shortest interval allowed couldn't be read")
	}
	if minutes < minimum {
		return fmt.Errorf("sync_interval_minutes is at least %d: the administrator set that as the shortest interval", minimum)
	}
	return nil
}

// syncIntervalRefused refuses saving an interval shorter than the minimum
// the person's policies set, or any when the policies can't be read, and
// reports whether it answered.
func (h *Handler) syncIntervalRefused(w http.ResponseWriter, r *http.Request, minutes int) bool {
	ctx := r.Context()
	minimum, err := policy.MinSyncIntervalForUser(ctx, h.mailAllowlistDB(), h.userID(ctx))
	switch {
	case err != nil:
		log.Printf("check the minimum sync interval: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.settings_unavailable"), http.StatusServiceUnavailable)
	case minutes < minimum:
		http.Error(w, i18n.T(ctx, "server.error.sync_interval_below_minimum", "interval", i18n.N(ctx, "settings.sync.minutes", minimum)), http.StatusBadRequest)
	default:
		return false
	}
	return true
}
