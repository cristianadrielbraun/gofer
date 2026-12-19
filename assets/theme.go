package assets

import _ "embed"

// ThemeBackgrounds lets the app paint the same colors before the main stylesheet loads.
//
//go:embed css/themes/backgrounds.css
var ThemeBackgrounds string
