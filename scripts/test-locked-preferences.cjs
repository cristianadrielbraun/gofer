const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// A preference the person's policies lock stays as it is whatever part of
// the page tries to change it, and which ones are locked is only ever what
// the server says.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/ui-settings.js'), 'utf8')

function load(server, cached) {
  const saved = []
  const context = {
    location: {search: ''},
    URLSearchParams,
    localStorage: {getItem() { return cached ? JSON.stringify(cached) : null }, setItem() {}},
    CustomEvent: function (name, options) { this.detail = options && options.detail },
    fetch(url, options) {
      if (options && options.method === 'PATCH') saved.push(JSON.parse(options.body))
      return Promise.resolve({ok: true, json: () => ({}), text: () => ''})
    },
    setTimeout(callback) { callback(); return 0 },
    clearTimeout() {},
    document: {
      body: {dataset: {uiSettings: JSON.stringify(Object.assign({timezone: 'UTC'}, server))}, dispatchEvent() {}},
      documentElement: {style: {setProperty() {}}, setAttribute() {}, getAttribute() { return null }, removeAttribute() {}, dataset: {}, classList: {toggle() {}, add() {}, remove() {}}},
      addEventListener() {},
      getElementById() { return null },
      querySelector() { return null },
      querySelectorAll() { return [] },
    },
  }
  context.window = context
  vm.runInNewContext(source + '\nwindow.GoferSettings = GoferSettings', context)
  return {settings: context.GoferSettings, saved}
}

const settle = () => new Promise(resolve => setImmediate(resolve))

;(async () => {
let page = load({theme_style: 'minimal', theme: 'light', locked_preferences: 'theme,theme_style'})
page.settings.set('theme_style', 'custom')
page.settings.set('theme', 'dark')
assert.equal(page.settings.get('theme_style'), 'minimal')
assert.equal(page.settings.get('theme'), 'light')
assert.equal(page.saved.length, 0, 'nothing is saved')
page.settings.set('compose_format', 'plain')
await settle()
assert.equal(page.saved.length, 1)
assert.equal(page.saved[0].compose_format, 'plain')

// A lock remembered from an earlier visit is gone once the server lifts it.
page = load({theme_style: 'minimal'}, {theme_style: 'minimal', locked_preferences: 'theme_style'})
page.settings.set('theme_style', 'express')
assert.equal(page.settings.get('theme_style'), 'express')

console.log('locked preferences: ok')
})().catch(error => { console.error(error); process.exit(1) })
