// A quoted message loads nothing from its sender while its remote content is
// blocked: text in a style never becomes a declaration, and what is left that
// would load something is held back or removed.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const fn = name => {
  const from = source.indexOf('\nfunction ' + name + '(') + 1
  assert.ok(from > 0, `${name} is missing`)
  return source.slice(from, source.indexOf('\n}\n', from) + 3)
}

const element = attrs => ({
  attrs,
  getAttribute: name => name in attrs ? attrs[name] : null,
  setAttribute: (name, value) => { attrs[name] = String(value) },
  removeAttribute: name => { delete attrs[name] },
})

let content
let remoteAllowed = false
const context = vm.createContext({
  document: { createElement: () => ({ content: { querySelectorAll: selector => content[selector] || [] }, set innerHTML(value) { this.html = value }, get innerHTML() { return this.html } }) },
  composeSourceRemoteAllowed: () => remoteAllowed,
  _composeDropImageRefs: html => html,
  _sanitizeComposeHTML: html => html,
  _composeHTMLForEditor: html => html,
  _composeQuotedInlineImages: html => html,
  _composePlainToHTML: text => text,
})
vm.runInContext(['_splitComposeStyle', '_sanitizeComposeStyle', '_mergeComposeStyle', '_composeHoldRemoteContent', 'composeSourceBodyHTML'].map(fn).join('\n'), context)

const clean = context._sanitizeComposeStyle
const beacon = 'background:url(https://images.example.com/p.png)'

// Quoted text stays text, in a property compose keeps and in one it drops.
assert.equal(clean(`content: "x;${beacon};y"`), '')
assert.equal(clean(`font-family: "x;${beacon};y"; color: red`), `font-family: "x;${beacon};y"; color: red`)
assert.equal(clean(`font-family: 'x\\';${beacon};y'; color: red`), `font-family: 'x\\';${beacon};y'; color: red`)
assert.equal(clean(`font-family: a\\;${beacon}`), `font-family: a\\;${beacon}`)
assert.equal(clean(`color: red /* it's; ${beacon}; */; width: 1px`), 'color: red; width: 1px')
// What is left open would take in what is written after it.
assert.equal(clean('color: red; font-family: "x'), 'color: red')
assert.equal(clean('color: red; width: calc(1px'), 'color: red')
assert.equal(clean('color: red; font-family: x\\'), 'color: red')
// A line break ends quoted text in a browser, and only that declaration.
assert.equal(clean('font-family: "x\n; color: red'), 'color: red')
const target = element({})
context._mergeComposeStyle(target, 'font-family: "x')
context._mergeComposeStyle(target, `font-family: "y;${beacon};z"`)
assert.equal(target.attrs.style, `font-family: "y;${beacon};z"`)
const open = element({ style: 'color: red; font-family: "x' })
context._mergeComposeStyle(open, `font-family: "y;${beacon};z"`)
assert.equal(open.attrs.style, `color: red; font-family: "y;${beacon};z"`)

// Ordinary styles are kept as written, and so is an image the user's own
// text or signature has.
const ordinary = 'mso-line-height-rule: exactly; border: 1px solid rgb(1, 2, 3); font: 14px "Open Sans", sans-serif'
assert.equal(clean(ordinary), ordinary)
assert.equal(clean(beacon), 'background: url(https://images.example.com/p.png)')
assert.equal(clean('background: url(data:image/png;base64,AAAA); color: red'), 'color: red')

// The last check goes by the properties the browser read.
const styled = props => {
  const names = Object.keys(props)
  const el = element({ style: 'x' })
  el.style = {
    get length() { return names.length },
    getPropertyValue: name => props[name],
    removeProperty: name => { names.splice(names.indexOf(name), 1); el.attrs.style = names.join() },
  }
  names.forEach((_, i) => Object.defineProperty(el.style, i, { get: () => names[i] }))
  return el
}
const load = () => {
  content = {
    img: [element({ src: 'https://images.example.com/a.png' }), element({ src: '', 'data-remote-src': 'https://images.example.com/b.png' }), element({ src: '/api/attachments/1/preview' })],
    '[style]': [styled({ 'background-image': 'url("https://images.example.com/p.png")', color: 'red', 'list-style-image': 'image-set("x" 1x)' }), styled({ background: 'URL (x)' }), styled({ color: 'red' })],
  }
}
load()
context.composeSourceBodyHTML({ html_body: '<p>Hi</p>' })
assert.deepEqual(content.img.map(img => img.attrs), [
  { 'data-compose-remote-src': 'https://images.example.com/a.png' },
  { 'data-compose-remote-src': 'https://images.example.com/b.png' },
  { src: '/api/attachments/1/preview' },
])
assert.deepEqual(content['[style]'].map(el => el.attrs), [{ style: 'color' }, {}, { style: 'x' }])

// With its remote content allowed, the quote keeps them.
remoteAllowed = true
load()
context.composeSourceBodyHTML({ html_body: '<p>Hi</p>' })
assert.equal(content.img[0].attrs.src, 'https://images.example.com/a.png')
assert.deepEqual(content['[style]'][0].attrs, { style: 'x' })

console.log('compose quote remote content: ok')
