package toast

import (
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// The Toaster renders every part toast.js and scripts/test-toast.cjs count
// on: the viewport as a popover for the top layer, Gofer's parts of a toast,
// and an icon for each type, with translated labels.
func TestToasterRendersTheParts(t *testing.T) {
	var out strings.Builder
	spanish := i18n.WithLocale(context.Background(), i18n.Locale("es"))
	if err := Toaster().Render(spanish, &out); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{
		`data-slot="toast-viewport" popover="manual"`,
		`aria-label="Notificaciones"`,
		`data-templ-toast-list`,
		`data-slot="toast" class="gofer-toast-card`,
		`data-slot="toast-content" class="gofer-toast-content`,
		`data-slot="toast-countdown" class="gofer-toast-progress-wrap"><div class="gofer-toast-progress"></div></div>`,
		`data-slot="toast-title"`,
		`data-slot="toast-description"`,
		`data-slot="toast-progress"`,
		`data-slot="toast-progress-bar"`,
		`data-slot="toast-actions"`,
		`data-slot="toast-action-label"`,
		`data-slot="toast-action"`,
		`data-slot="toast-close" class="gofer-toast-dismiss" aria-label="Cerrar">x</button>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s in %s", want, html)
		}
	}
	for templateType, icon := range map[Type]string{
		TypeSuccess: "success", TypeInfo: "info", TypeWarning: "warning", TypeError: "error", TypeLoading: "spinner",
	} {
		start := strings.Index(html, `data-templ-toast-icon="`+string(templateType)+`"`)
		if start < 0 {
			t.Errorf("no icon for %s", templateType)
			continue
		}
		end := strings.Index(html[start:], "</template>")
		if !strings.Contains(html[start:start+end], `data-toast-icon="`+icon+`"`) {
			t.Errorf("the %s icon isn't Gofer's %s icon: %s", templateType, icon, html[start:start+end])
		}
	}
}

// A server toast asks for the toaster's timeout with 0 and for one that
// stays until it's closed with a negative timeout.
func TestToastTimeout(t *testing.T) {
	for timeout, want := range map[int]string{0: "", 5000: ` data-templ-timeout="5000"`, -1: ` data-templ-timeout="-1"`} {
		var out strings.Builder
		if err := Toast(Props{Type: TypeError, Timeout: timeout, Description: "Refused."}).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		html := out.String()
		if got := strings.Contains(html, "data-templ-timeout"); got != (want != "") || (want != "" && !strings.Contains(html, want)) {
			t.Errorf("timeout %d: got %s, want %q", timeout, html, want)
		}
	}
}

// Expand tells toast.js to keep the toasts spread out; without it the
// viewport has no such attribute and the toasts pile up like v2's.
func TestToasterExpand(t *testing.T) {
	for _, tc := range []struct {
		props ToasterProps
		want  bool
	}{
		{ToasterProps{}, false},
		{ToasterProps{Expand: true}, true},
	} {
		var out strings.Builder
		if err := Toaster(tc.props).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), `data-templ-expand="true"`); got != tc.want {
			t.Errorf("Expand %v: data-templ-expand present = %v", tc.props.Expand, got)
		}
	}
}
