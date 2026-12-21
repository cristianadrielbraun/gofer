// Links in a message open in a new tab, image map areas included: one opened
// in the message's frame would show the page it leads to inside Gofer.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const go = fs.readFileSync(path.join(__dirname, '../internal/handler/handler.go'), 'utf8')
const start = go.indexOf('func emailExternalLinksScript()')
assert.ok(start >= 0, 'emailExternalLinksScript is missing')
const script = go.slice(go.indexOf('<script>', start) + '<script>'.length, go.indexOf('</script>', start))

// Elements that know their tag, attributes and parent: enough for the
// selectors the script uses, a tag with [href].
function element(tag, attrs, parent) {
  const el = {
    tagName: tag, attrs: { ...attrs }, parent,
    getAttribute: name => name in el.attrs ? el.attrs[name] : null,
    setAttribute: (name, value) => { el.attrs[name] = String(value) },
    relList: { add: (...values) => { el.attrs.rel = [el.attrs.rel, ...values].filter(Boolean).join(' ') } },
    matches: selector => selector.split(',').some(part => {
      const m = part.trim().match(/^(\w+)\[href\]$/)
      assert.ok(m, `unexpected selector ${part}`)
      return m[1] === tag && 'href' in el.attrs
    }),
    closest: selector => {
      for (let node = el; node; node = node.parent) if (node.matches(selector)) return node
      return null
    },
  }
  Object.defineProperty(el, 'href', { get: () => el.attrs.href })
  return el
}

const map = element('map', {})
const area = element('area', { href: 'https://example.com/menu' }, map)
const link = element('a', { href: 'https://example.com/' })
const later = element('area', { href: 'https://example.com/later' }, map)
const all = [map, area, link]
let click = null
const context = vm.createContext({
  URL, location: { host: 'gofer.example' }, parent: { postMessage() {} },
  document: {
    querySelectorAll: selector => ({ forEach: fn => all.filter(el => el.matches(selector)).forEach(fn) }),
    addEventListener: (type, fn) => { if (type === 'click') click = fn },
  },
})
vm.runInContext(script, context)

for (const [name, el] of [['link', link], ['area', area]]) {
  assert.equal(el.attrs.target, '_blank', name)
  assert.match(el.attrs.rel, /noopener/, name)
}
// One added after the message loaded is fixed when clicked.
click({ target: later, preventDefault() {} })
assert.equal(later.attrs.target, '_blank')
assert.match(later.attrs.rel, /noopener/)

console.log('email body links: ok')
