package handler

import (
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/views"
)

// handleAdminConfiguration lists every environment setting with the value
// Gofer started with. It changes nothing: the settings live in the
// environment and take effect at the next start.
func (h *Handler) handleAdminConfiguration(w http.ResponseWriter, r *http.Request) {
	if h.auth == nil || !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionConfiguration,
		Content: views.AdminConfigurationPage(h.configuration),
	})
}
