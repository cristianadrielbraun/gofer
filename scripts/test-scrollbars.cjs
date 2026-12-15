// Scrollbars, in Appearance: the page carries the choice, and Show while
// scrolling marks an area while it scrolls and for a second after.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/ui-settings.js'), 'utf8')

function element() {
  const attributes = new Map()
  return {
    nodeType: 1,
    getAttribute: name => attributes.has(name) ? attributes.get(name) : null,
    hasAttribute: name => attributes.has(name),
    setAttribute(name, value) { attributes.set(name, String(value)) },
    removeAttribute(name) { attributes.delete(name) },
    toggleAttribute(name, on) { if (on) attributes.set(name, ''); else attributes.delete(name) },
  }
}

function load(saved, cached) {
  const writes = []
  const timers = new Map()
  let nextTimer = 1
  let scrolled = null
  const root = element()
  const context = {
    location: {search: ''},
    URLSearchParams,
    localStorage: {
      getItem() { return JSON.stringify({scrollbars: cached}) },
      setItem() {},
    },
    CustomEvent: class {},
    WeakMap,
    setTimeout(fn) { timers.set(nextTimer, fn); return nextTimer++ },
    clearTimeout(id) { timers.delete(id) },
    fetch(url, options) {
      assert.equal(url, '/api/settings/ui')
      assert.equal(options.method, 'PATCH')
      writes.push(JSON.parse(options.body))
      return Promise.resolve({ok: true})
    },
    document: {
      body: {
        dataset: {uiSettings: JSON.stringify({timezone: 'UTC', scrollbars: saved})},
        dispatchEvent() {},
      },
      documentElement: root,
      scrollingElement: element(),
      addEventListener(name, fn, options) {
        if (name !== 'scroll') return
        assert.equal(options.capture, true, 'element scrolls do not bubble, so listen while capturing')
        assert.equal(options.passive, true)
        scrolled = fn
      },
      getElementById() { return null },
      querySelector() { return null },
    },
  }
  context.window = context
  vm.runInNewContext(source, context)
  const runTimers = () => { const due = [...timers.values()]; timers.clear(); due.forEach(fn => fn()) }
  return {settings: context.GoferSettings, root, writes, scroll: target => scrolled({target}), runTimers, timers, document: context.document}
}

;(async () => {
  const active = load('scrolling', 'hide')
  assert.equal(active.root.getAttribute('data-scrollbars'), 'scrolling', 'the server value wins over the local cache on load')

  const pane = element()
  active.scroll(pane)
  assert.equal(pane.hasAttribute('data-scrollbar-active'), true, 'a scrolling area shows its bar')
  active.scroll(pane)
  assert.equal(active.timers.size, 1, 'each scroll restarts the one timer')
  active.runTimers()
  assert.equal(pane.hasAttribute('data-scrollbar-active'), false, 'the bar goes once scrolling stops')

  active.scroll(active.document)
  assert.equal(active.document.scrollingElement.hasAttribute('data-scrollbar-active'), true, 'the page itself counts as an area')

  const page = load('show', 'hide')
  assert.equal(page.root.getAttribute('data-scrollbars'), null, 'always showing adds nothing to the page')
  const other = element()
  page.scroll(other)
  assert.equal(other.hasAttribute('data-scrollbar-active'), false, 'no marks unless showing while scrolling')

  page.settings.set('scrollbars', 'hide')
  assert.equal(page.root.getAttribute('data-scrollbars'), 'hide', 'the choice applies at once')
  await page.settings.saveNow()
  assert.equal(page.writes[0].scrollbars, 'hide')

  page.settings.set('scrollbars', 'show')
  assert.equal(page.root.getAttribute('data-scrollbars'), null)
  await page.settings.saveNow()
  assert.equal(page.writes[1].scrollbars, 'show')

  console.log('scrollbars: ok')
})().catch(error => { console.error(error); process.exit(1) })
