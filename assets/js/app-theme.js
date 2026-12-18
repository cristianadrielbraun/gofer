(function () {
  var themeColor = document.querySelector('meta[name="theme-color"]')
  if (!themeColor) return
  var root = document.documentElement

  // The head loads this after the palette and saved overrides, before the app
  // renders. Use the same background as the page for the browser's tint.
  function syncThemeColor() {
    var color = getComputedStyle(root).getPropertyValue("--background").trim()
    if (themeColor.content !== color) themeColor.content = color
  }

  syncThemeColor()

  // Appearance changes the root mode and style or replaces a palette in place.
  var observer = new MutationObserver(syncThemeColor)
  observer.observe(root, { attributes: true, attributeFilter: ["class", "data-theme"] })
  document.querySelectorAll("style[data-custom-theme], style[data-theme-colors]").forEach(function (palette) {
    observer.observe(palette, { childList: true })
  })
})()
