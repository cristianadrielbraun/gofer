const assert = require("node:assert/strict")
const { readFileSync } = require("node:fs")
const { join } = require("node:path")
const { test } = require("node:test")
const { runInNewContext } = require("node:vm")

const source = readFileSync(join(__dirname, "../assets/js/app-theme.js"), "utf8")

test("installed app tint and color scheme follow the rendered theme and palette overrides", () => {
  const root = { classList: new Set(["dark"]) }
  root.classList.contains = root.classList.has
  const palettes = [{}, {}, {}, {}]
  const themeColor = { content: "#ffffff" }
  const colorScheme = { content: "light" }
  const observed = new Map()
  let background = "#141210"
  let update
  const document = {
    documentElement: root,
    querySelector(selector) {
      if (selector === 'meta[name="color-scheme"]') return colorScheme
      assert.equal(selector, 'meta[name="theme-color"]')
      return themeColor
    },
    querySelectorAll(selector) {
      assert.equal(selector, "style[data-custom-theme], style[data-theme-colors]")
      return palettes
    },
  }

  runInNewContext(source, {
    document,
    getComputedStyle(element) {
      assert.equal(element, root)
      return {
        getPropertyValue(property) {
          assert.equal(property, "--background")
          return " " + background
        },
      }
    },
    MutationObserver: class {
      constructor(callback) {
        update = callback
      }

      observe(element, options) {
        observed.set(element, options)
      }
    },
  })

  assert.equal(themeColor.content, "#141210")
  assert.equal(colorScheme.content, "dark")
  assert.deepEqual(Array.from(observed.get(root).attributeFilter), ["class", "data-theme"])
  for (const palette of palettes) {
    assert.equal(observed.get(palette).childList, true)
  }

  root.classList.delete("dark")
  background = "#ffffff"
  update()
  assert.equal(themeColor.content, "#ffffff")
  assert.equal(colorScheme.content, "light")

  background = "#233c4d"
  update()
  assert.equal(themeColor.content, "#233c4d")
  assert.equal(colorScheme.content, "light")
})
