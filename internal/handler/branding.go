package handler

import (
	"log"
	"net/http"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// BrandingMiddleware lets the pages of a request show the server's name,
// sign-in message and support link, in managed mode, the only one with
// administrators to set them. They're read from the policies only when a
// page shows them; a failed read shows none and is logged.
func (h *Handler) BrandingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.auth == nil || h.auth.Config().AuthenticationMode() != auth.ModeManaged || strings.HasPrefix(r.URL.Path, "/assets/") {
			next.ServeHTTP(w, r)
			return
		}
		request := r.Context()
		ctx := views.WithBranding(request, func() views.Branding {
			branding, err := policy.BrandingForInstance(request, h.mailAllowlistDB())
			if err != nil {
				log.Printf("branding: %v", err)
				return views.Branding{}
			}
			return views.Branding{ServerName: branding.ServerName, SignInMessage: branding.SignInMessage, SupportHref: policy.SupportHref(branding.SupportLink)}
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
