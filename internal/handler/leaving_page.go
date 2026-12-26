package handler

import (
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/views"
)

// redirectFormOutside answers a submitted form by sending the browser to
// address, on another site or in an app. Gofer's pages may send forms only
// to Gofer (httpguard.PagePolicy), and most browsers hold every redirect
// that follows a form to that too. Allowing the address wouldn't be enough,
// because a sign-in service may pass people on to further ones. So the
// answer is a page of its own that opens the address, which is no longer
// part of sending the form. Any other request gets a plain redirect with
// status, and so does an address within Gofer.
func redirectFormOutside(w http.ResponseWriter, r *http.Request, address string, status int) {
	target, err := url.Parse(address)
	if r.Method != http.MethodPost || err != nil || target.Scheme == "" {
		http.Redirect(w, r, address, status)
		return
	}
	place := ""
	if target.Scheme == "http" || target.Scheme == "https" {
		place = strings.ToLower(target.Hostname())
	}
	// The address can carry a sign-in code, so no copy of it is kept.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.LeavingPage(address, place).Render(r.Context(), w); err != nil {
		log.Printf("render the page that opens another site: %v", err)
	}
}
