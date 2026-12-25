const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/ui-settings.js'), 'utf8')
const placementStart = source.indexOf('  function applyAttachmentPosition(')
const placementEnd = source.indexOf('  GoferSettings = {', placementStart)
const swapStart = source.indexOf('  document.addEventListener("htmx:afterSwap",')
const swapEnd = source.indexOf('  GoferSettings.init()', swapStart)
assert.ok(placementStart >= 0 && placementEnd > placementStart)
assert.ok(swapStart >= 0 && swapEnd > swapStart)

let trays = []
let afterSwap
const document = {
  querySelectorAll: () => trays,
  addEventListener(name, callback) {
    assert.equal(name, 'htmx:afterSwap')
    afterSwap = callback
  },
}
const cache = {}
const context = vm.createContext({
  document,
  _cache: cache,
  isPanelSizeKey: () => false,
  isSectionKey: () => false,
})
vm.runInContext(source.slice(placementStart, placementEnd) + source.slice(swapStart, swapEnd), context)

function message(thread) {
  const classes = new Set([thread ? 'mt-5' : 'mb-6'])
  const download = {
    focus(options) {
      assert.equal(options.preventScroll, true)
      document.activeElement = this
    },
  }
  const tray = {
    name: 'attachments',
    children: [download],
    classList: {toggle: (name, enabled) => enabled ? classes.add(name) : classes.delete(name)},
    contains: node => node === download,
    get nextElementSibling() {
      return content.children[content.children.indexOf(this) + 1] || null
    },
  }
  const details = thread ? {name: 'details', open: false} : null
  const content = {
    children: thread ? [{name: 'header'}, tray, details] : [tray, {name: 'controls'}, {name: 'body'}],
    moves: 0,
    get firstElementChild() { return this.children[0] },
    querySelector: () => details,
    insertBefore(node, before) {
      this.moves++
      this.children = this.children.filter(child => child !== node)
      this.children.splice(before ? this.children.indexOf(before) : this.children.length, 0, node)
      if (node.contains(document.activeElement)) document.activeElement = null
    },
  }
  tray.parentElement = content
  const order = () => content.children.map(node => node.name)
  return {tray, download, classes, content, order}
}

const single = message(false)
const thread = message(true)
trays = [single.tray, thread.tray]
context.applySetting('attachment_position', 'top')
assert.equal(single.content.moves + thread.content.moves, 0, 'default Top keeps the original DOM')
afterSwap({target: {querySelectorAll: () => assert.fail('default Top needs no scan')}})

document.activeElement = single.download
cache.attachment_position = 'bottom'
context.applySetting('attachment_position', 'bottom')
assert.deepEqual(single.order(), ['controls', 'body', 'attachments'])
assert.deepEqual(thread.order(), ['header', 'details', 'attachments'])
assert.equal(thread.content.children[1].open, false)
assert.deepEqual([...single.classes], ['mt-6'])
assert.deepEqual([...thread.classes], ['mt-5'])
assert.equal(document.activeElement, single.download)
assert.equal(single.content.children.at(-1), single.tray)
assert.equal(single.tray.children[0], single.download)

const reopened = message(false)
afterSwap({target: {querySelectorAll: () => [reopened.tray]}})
assert.deepEqual(reopened.order(), ['controls', 'body', 'attachments'])
assert.equal(single.content.moves, 1, 'a swap only applies to its own subtree')
afterSwap({target: {querySelectorAll: () => [reopened.tray]}})
assert.equal(reopened.content.moves, 1, 'the same position does not reinsert the tray')

cache.attachment_position = 'top'
trays.push(reopened.tray)
context.applySetting('attachment_position', 'top')
assert.deepEqual(single.order(), ['attachments', 'controls', 'body'])
assert.deepEqual(thread.order(), ['header', 'attachments', 'details'])
assert.deepEqual([...single.classes], ['mb-6'])
assert.deepEqual(reopened.order(), ['attachments', 'controls', 'body'])

console.log('Attachment position checks passed')
