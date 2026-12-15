package views

import "fmt"

// scheduleTimeItems lists the two-digit values from 0 up to (not including)
// limit in steps of step, for the scheduled-send hour and minute menus.
func scheduleTimeItems(limit, step int) []string {
	var items []string
	for value := 0; value < limit; value += step {
		items = append(items, fmt.Sprintf("%02d", value))
	}
	return items
}
