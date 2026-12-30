// Clicks in a calendar, which has data-mode="single", must not change the theme.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/settings-page.js'), 'utf8')
const start = source.indexOf('// Appearance tab')
const end = source.indexOf('\n})();', start)
assert(start >= 0 && end > start)

const listeners = {}
const saved = []
vm.runInNewContext(source.slice(start, end + '\n})();'.length), {
  document: { addEventListener: (type, fn) => { listeners[type] = fn }, querySelectorAll: () => [] },
  GoferSettings: { set: (key, value) => saved.push([key, value]) },
})

// An element that answers closest() for "[a]" and "[a] [b]" selectors.
function element(attributes, parent) {
  const node = {
    parent,
    dataset: { mode: attributes['data-mode'] },
    closest(selector) {
      const names = selector.split(' ').map(part => part.slice(1, -1))
      const own = names.pop()
      const has = (from, name) => { for (; from; from = from.parent) if (name in from.attributes) return true; return false }
      for (let at = node; at; at = at.parent) {
        if (own in at.attributes && names.every(name => has(at.parent, name))) return at
      }
      return null
    },
    attributes,
  }
  return node
}

const calendar = element({ 'data-mode': 'single' })
listeners.click({ target: element({}, calendar) })
assert.deepEqual(saved, [])

const picker = element({ 'data-mode-picker': '' })
const dark = element({ 'data-mode': 'dark' }, picker)
listeners.click({ target: element({}, dark) })
assert.deepEqual(saved, [['theme', 'dark']])

console.log('theme mode click: ok')
