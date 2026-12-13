const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/ui-settings.js'), 'utf8')

function load(saved, cached) {
  const rootAttributes = new Set()
  const writes = []
  const context = {
    location: {search: ''},
    URLSearchParams,
    localStorage: {
      getItem() { return JSON.stringify({hide_scrollbars: cached}) },
      setItem() {},
    },
    CustomEvent: class {},
    setTimeout,
    clearTimeout,
    fetch(url, options) {
      assert.equal(url, '/api/settings/ui')
      assert.equal(options.method, 'PATCH')
      writes.push(JSON.parse(options.body))
      return Promise.resolve({ok: true})
    },
    document: {
      body: {
        dataset: {uiSettings: JSON.stringify({timezone: 'UTC', hide_scrollbars: saved})},
        dispatchEvent() {},
      },
      documentElement: {
        toggleAttribute(name, on) {
          if (on) rootAttributes.add(name)
          else rootAttributes.delete(name)
        },
        setAttribute() {},
      },
      getElementById() { return null },
      querySelector() { return null },
    },
  }
  context.window = context
  vm.runInNewContext(source, context)
  return {settings: context.GoferSettings, rootAttributes, writes}
}

;(async () => {
  const active = load('true', 'false')
  assert.equal(active.rootAttributes.has('data-hide-scrollbars'), true, 'apply the saved value on load')

  const page = load('false', 'true')
  assert.equal(page.rootAttributes.has('data-hide-scrollbars'), false, 'prefer the server value over the local cache')

  page.settings.set('hide_scrollbars', 'true')
  assert.equal(page.rootAttributes.has('data-hide-scrollbars'), true, 'hide immediately')
  await page.settings.saveNow()
  assert.equal(page.writes[0].hide_scrollbars, 'true')

  page.settings.set('hide_scrollbars', 'false')
  assert.equal(page.rootAttributes.has('data-hide-scrollbars'), false, 'restore immediately')
  await page.settings.saveNow()
  assert.equal(page.writes[1].hide_scrollbars, 'false')

  console.log('hide scrollbars: ok')
})().catch(error => { console.error(error); process.exit(1) })
