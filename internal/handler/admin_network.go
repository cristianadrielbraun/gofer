package handler

import (
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/views"
)

// handleAdminNetwork shows how Gofer is reached: its address, who may
// connect, and Outlook's change announcements, with the risky combinations
// in them. It changes nothing; these are environment settings, as Gofer
// read them at start.
func (h *Handler) handleAdminNetwork(w http.ResponseWriter, r *http.Request) {
	if h.auth == nil || !h.auth.IsEnabled() || h.network == nil {
		http.NotFound(w, r)
		return
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionNetwork,
		Content: views.AdminNetworkPage(h.network.Summary(true)),
	})
}
