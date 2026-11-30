// HTML checklists: a list item that starts with ☐ or ☑ is a checklist
// item, shown without its bullet. Over its box the pointer is a hand, and a
// click there ticks it; elsewhere, and in plain text or Markdown, neither.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => {
  const from = source.indexOf(start)
  assert.ok(from >= 0, `${start} is missing`)
  const to = source.indexOf(end, from)
  assert.ok(to > from, `${end} is missing`)
  return source.slice(from, to)
}

// A small element tree with what the checklist code reads. Each character
// of a text node is 10px wide on its own 20px line, from its left.
class Text {
  constructor(value, left) { this.nodeType = 3; this.nodeValue = value; this.left = left || 0; this.parentNode = null }
}
class Element {
  constructor(tag, attrs, children) {
    this.nodeType = 1
    this.tagName = tag.toUpperCase()
    this.attrs = { ...attrs }
    this.style = { listStyleType: '' }
    if (this.attrs.style) this.style.listStyleType = /list-style-type:\s*(\w+)/.exec(this.attrs.style)[1]
    delete this.attrs.style
    this.childNodes = children.map(child => typeof child === 'string' ? new Text(child) : child)
    this.childNodes.forEach(child => { child.parentNode = this })
  }
  matches(selector) {
    if (selector === 'li') return this.tagName === 'LI'
    return selector === '[data-compose-editor]' && 'data-compose-editor' in this.attrs
  }
  closest(selector) {
    for (let el = this; el; el = el.parentNode) if (el.matches(selector)) return el
    return null
  }
  contains(node) {
    for (let at = node; at; at = at.parentNode) if (at === this) return true
    return false
  }
  querySelectorAll(selector) {
    const found = []
    const walk = el => el.childNodes.forEach(child => { if (child.nodeType === 1) { if (child.matches(selector)) found.push(child); walk(child) } })
    walk(this)
    return found
  }
  getAttribute(name) {
    if (name === 'style') return this.style.listStyleType ? 'list-style-type: ' + this.style.listStyleType : null
    return name in this.attrs ? this.attrs[name] : null
  }
  hasAttribute(name) { return this.getAttribute(name) !== null }
  setAttribute(name, value) { this.attrs[name] = value }
  removeAttribute(name) { if (name === 'style') this.style.listStyleType = ''; else delete this.attrs[name] }
}
const h = (tag, attrs, ...children) => new Element(tag, attrs, children)
const texts = root => {
  const found = []
  const walk = node => node.nodeType === 3 ? found.push(node) : node.childNodes.forEach(walk)
  walk(root)
  return found
}

const listeners = {}
const typed = []
const context = vm.createContext({
  Node: { TEXT_NODE: 3, ELEMENT_NODE: 1 },
  NodeFilter: { SHOW_TEXT: 4 },
  document: {
    addEventListener: (type, fn) => { listeners[type] = fn },
    createTreeWalker(root) {
      const nodes = texts(root)
      let i = -1
      return { get currentNode() { return nodes[i] }, nextNode() { i++; return i < nodes.length } }
    },
    createRange() {
      return {
        setStart(node, offset) { this.node = node; this.offset = offset },
        setEnd() {},
        getBoundingClientRect() { const left = this.node.left + this.offset * 10; return { left, right: left + 10, top: 0, bottom: 20 } },
      }
    },
    execCommand: (command, ui, value) => typed.push(command + ' ' + value),
  },
  window: { getSelection: () => ({ removeAllRanges() {}, addRange() {} }) },
  composeWritesText: form => form.format !== 'html',
  _composeFormFrom: el => el.form,
})
vm.runInContext(slice('// A checklist item, in HTML, is a list item', 'function composeExec('), context)

// The box is the item's first character, after any spaces; an item that
// starts with text, or with a nested list, isn't a checklist item.
const box = li => { const found = context._composeChecklistBox(li); return found && [found.box, found.offset] }
assert.deepEqual(box(h('li', {}, '☐ Pack boots')), ['☐', 0])
assert.deepEqual(box(h('li', {}, '  ', h('b', {}, ' ☑ Book a table'))), ['☑', 1])
assert.equal(box(h('li', {}, 'Pack ☐ boots')), null)
assert.equal(box(h('li', {}, h('ul', {}, h('li', {}, '☐ Inner')))), null)

// Checklist items lose their bullet, and get it back without their box;
// a quoted item without one keeps its own style.
const packed = h('li', {}, '☐ Pack boots')
const unboxed = h('li', { 'data-compose-checklist': '', style: 'list-style-type: none' }, 'Bring a jacket')
const quoted = h('li', { style: 'list-style-type: none' }, 'Menu')
context._syncComposeChecklist(h('div', {}, h('ul', {}, packed, unboxed, quoted)))
assert.equal(packed.style.listStyleType, 'none')
assert.equal(packed.hasAttribute('data-compose-checklist'), true)
assert.equal(unboxed.getAttribute('style'), null)
assert.equal(unboxed.hasAttribute('data-compose-checklist'), false)
assert.equal(quoted.style.listStyleType, 'none')

// Over the box, and only there, the pointer is a hand and a click ticks.
const item = h('li', {}, '☐ Pack boots')
item.childNodes[0].left = 40
const editor = h('div', { 'data-compose-editor': '' }, h('ul', {}, item))
editor.form = { format: 'html' }
const at = (x, target = item) => ({ target, clientX: x, clientY: 10 })
listeners.mousemove(at(45))
assert.equal(editor.hasAttribute('data-compose-over-box'), true)
listeners.mousemove(at(80))
assert.equal(editor.hasAttribute('data-compose-over-box'), false)
listeners.click(at(80))
assert.deepEqual(typed, [])
listeners.click(at(45))
assert.deepEqual(typed, ['insertText ☑'])
// Plain text and Markdown have no boxes to click.
editor.form.format = 'markdown'
listeners.mousemove(at(45))
assert.equal(editor.hasAttribute('data-compose-over-box'), false)
listeners.click(at(45))
assert.deepEqual(typed, ['insertText ☑'])

console.log('compose checklist ok')
