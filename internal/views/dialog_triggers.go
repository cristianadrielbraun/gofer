package views

import (
	"github.com/a-h/templ"

	"github.com/cristianadrielbraun/gofer/components/dialog"
)

// dialogMenuItemTrigger makes a menu item open the dialog id. v2's
// dialog.TriggerFor also sets a slot, a tab stop and a button type, which
// belong to the menu item (the menu finds its items by their slot and moves
// the tab stop between them), so only what opens the dialog is kept.
func dialogMenuItemTrigger(id string) templ.Attributes {
	attributes := dialog.TriggerFor(id)
	delete(attributes, "data-slot")
	delete(attributes, "tabindex")
	delete(attributes, "type")
	return attributes
}
