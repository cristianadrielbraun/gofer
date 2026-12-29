// Unread messages: the list carries "Highlight unread messages", and the
// color editor's Unread follows Primary until it gets a color of its own.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const read = name => fs.readFileSync(path.join(__dirname, '../assets/js', name), 'utf8')

function element(attributes = {}) {
  const values = new Map(Object.entries(attributes))
  return {
    nodeType: 1,
    dataset: {},
    style: {},
    classList: { contains: () => false, toggle() {} },
    getAttribute: name => values.has(name) ? values.get(name) : null,
    hasAttribute: name => values.has(name),
    setAttribute(name, value) { values.set(name, String(value)) },
    removeAttribute(name) { values.delete(name) },
    toggleAttribute(name, on) { if (on) values.set(name, ''); else values.delete(name) },
    addEventListener() {},
    querySelector: () => null,
    querySelectorAll: () => [],
    remove() {},
  }
}

// The list is marked when it loads and as the switch changes.
function list(saved) {
  const scroll = Object.assign(element(), { id: 'mail-list-scroll' })
  const context = {
    location: { search: '' },
    URLSearchParams,
    localStorage: { getItem: () => null, setItem() {} },
    CustomEvent: class {},
    WeakMap,
    setTimeout() {},
    clearTimeout() {},
    fetch: () => Promise.resolve({ ok: true }),
    document: {
      body: { dataset: { uiSettings: JSON.stringify({ timezone: 'UTC', mail_highlight_unread: saved }) }, dispatchEvent() {} },
      documentElement: element(),
      addEventListener() {},
      getElementById: id => id === 'mail-list-scroll' ? scroll : null,
      querySelector: selector => selector === '#mail-list-scroll' ? scroll : null,
      querySelectorAll: () => [],
    },
  }
  context.window = context
  vm.runInNewContext(read('ui-settings.js'), context)
  context.applyMailCardLayoutSettings()
  return { scroll, settings: context.GoferSettings }
}

const highlighted = scroll => scroll.hasAttribute('data-mail-highlight-unread')
assert.equal(highlighted(list(undefined).scroll), false, 'highlighting is off by default')
assert.equal(highlighted(list('true').scroll), true)
{
  const { scroll, settings } = list('false')
  settings.set('mail_highlight_unread', 'true')
  assert.equal(highlighted(scroll), true, 'the switch applies at once')
  settings.set('mail_highlight_unread', 'false')
  assert.equal(highlighted(scroll), false)
}

// The color editor, with a Primary and an Unread row. The page already has a
// saved Unread color, which the probe for the shipped colors inherits.
{
  const source = read('settings-page.js')
  const start = source.indexOf('// Style colors. A style')
  const end = source.indexOf('// Theme builder. Custom themes')
  assert(start >= 0 && end > start, 'missing the color editor')

  function row(name, follows) {
    const parts = {
      '[data-theme-colors-input]': { value: '' },
      '[data-theme-colors-value]': { textContent: '' },
      '[data-theme-colors-reset]': { classList: { toggle() {} } },
    }
    return Object.assign(element({ 'data-theme-colors-row': name, 'data-theme-colors-follows': follows }), {
      querySelector: selector => parts[selector],
      shown: () => parts['[data-theme-colors-value]'].textContent,
    })
  }
  const rows = { primary: row('primary', ''), unread: row('unread', 'primary') }
  const dialog = Object.assign(element(), {
    querySelectorAll: selector => selector === '[data-theme-colors-row]' ? Object.values(rows) : [],
    querySelector: selector => Object.values(rows).find(r => selector === `[data-theme-colors-row="${r.getAttribute('data-theme-colors-row')}"]`) || null,
  })
  const handlers = {}
  const saved = { theme_colors_classic: '{"light":{"unread":"#c02040"}}' }
  const context = {
    document: {
      documentElement: element(),
      body: { appendChild() {} },
      head: { appendChild() {} },
      createElement: () => element(),
      getElementById: id => id === 'theme-colors-dialog' ? dialog : null,
      querySelector: () => null,
      addEventListener(type, fn) { handlers[type] = fn },
    },
    getComputedStyle: () => ({ getPropertyValue: name => ({ '--primary': '#8f4c14', '--unread': '#c02040' })[name] || '' }),
    GoferSettings: { get: key => saved[key], set(key, value) { saved[key] = value } },
    goferT: key => key,
    goferTn: key => key,
    fetch: () => new Promise(() => {}),
    setTimeout: () => 1,
    clearTimeout() {},
  }
  context.window = { templ: { dialog: { open() {}, close() {} } } }
  vm.runInNewContext(source.slice(start, end), context)

  const click = (attribute, value) => handlers.click({
    target: { closest: selector => selector === `[${attribute}]` ? { getAttribute: () => value } : null },
  })
  const pick = (name, value) => handlers.input({ target: { matches: () => true, value, getAttribute: () => name } })

  click('data-theme-colors-edit', 'classic')
  assert.equal(rows.unread.shown(), '#c02040', 'the saved color is shown')
  click('data-theme-colors-reset', 'unread')
  assert.equal(rows.unread.shown(), '#8f4c14', 'a reset goes back to Primary, not to the saved color')
  assert.equal(rows.unread.getAttribute('data-changed'), 'false')
  pick('primary', '#1d4ed8')
  assert.equal(rows.unread.shown(), '#1d4ed8', 'Unread follows a changed Primary')
  assert.equal(rows.unread.getAttribute('data-changed'), 'false')
  pick('unread', '#c02040')
  pick('primary', '#2f6f4e')
  assert.equal(rows.unread.shown(), '#c02040', 'its own color stays when Primary changes')
  click('data-theme-colors-save', '')
  assert.deepEqual(JSON.parse(saved.theme_colors_classic), { light: { unread: '#c02040', primary: '#2f6f4e' } })
}

console.log('Unread color tests passed')
