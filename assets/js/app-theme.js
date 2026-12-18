(function () {
  var themeColor = document.querySelector('meta[name="theme-color"]')
  var colorScheme = document.querySelector('meta[name="color-scheme"]')
  if (!themeColor) return
  var root = document.documentElement

  function syncThemeColor() {
    var scheme = root.classList.contains("dark") ? "dark" : "light"
    if (colorScheme && colorScheme.content !== scheme) colorScheme.content = scheme
    var color = getComputedStyle(root).getPropertyValue("--background").trim()
    if (color && themeColor.content !== color) themeColor.content = color
  }

  syncThemeColor()

  // Appearance changes the root mode and style or replaces a palette in place.
  var observer = new MutationObserver(syncThemeColor)
  observer.observe(root, { attributes: true, attributeFilter: ["class", "data-theme"] })
  document.querySelectorAll("style[data-custom-theme], style[data-theme-colors]").forEach(function (palette) {
    observer.observe(palette, { childList: true })
  })
})()
