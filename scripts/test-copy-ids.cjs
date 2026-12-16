// Checks renewCopyIds in assets/js/app.js: a copy of a template, such as a
// contact's new phone row with its label select, gets ids of its own, and
// its parts point at them, so the copy's select opens its own list.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('var renewedCopyCount = 0')
const end = source.indexOf('// collapseContactSection closes', start)
assert(start >= 0 && end > start, 'renewCopyIds was not found')

class Element {
  constructor(attrs = {}, ...children) {
    this.attrs = { ...attrs }
    this.children = children
  }
  get id() { return this.attrs.id || '' }
  set id(v) { this.attrs.id = v }
  get attributes() { return Object.keys(this.attrs).map((name) => ({ name, value: this.attrs[name] })) }
  getAttribute(name) { return name in this.attrs ? this.attrs[name] : null }
  setAttribute(name, value) { this.attrs[name] = String(value) }
  querySelectorAll() { return this.children.flatMap((c) => [c, ...c.querySelectorAll('*')]) }
}

// A select as v2 draws it, inside a row.
function row() {
  const trigger = new Element({ id: 'sel-trigger', 'aria-controls': 'sel-list', 'data-templ-controls': 'sel-list', 'aria-labelledby': 'label sel-trigger' })
  const list = new Element({ id: 'sel-list', 'aria-labelledby': 'sel-trigger' })
  const input = new Element({ name: 'phone_label', value: 'sel-list-ish' })
  return { root: new Element({ class: 'row' }, new Element({ id: 'sel' }, trigger, list, input)), trigger, list, input }
}

const context = vm.createContext({})
vm.runInContext(source.slice(start, end), context)

const first = row()
context.renewCopyIds(first.root)
const second = row()
context.renewCopyIds(second.root)

assert.notEqual(first.trigger.id, 'sel-trigger', 'the copy has an id of its own')
assert.notEqual(first.trigger.id, second.trigger.id, 'and so has every other copy')
assert.equal(first.trigger.getAttribute('aria-controls'), first.list.id, 'its trigger names its own list')
assert.equal(first.trigger.getAttribute('data-templ-controls'), first.list.id)
assert.equal(first.list.getAttribute('aria-labelledby'), first.trigger.id)
assert.equal(first.trigger.getAttribute('aria-labelledby'), 'label ' + first.trigger.id, 'ids outside the copy stay as they are')
assert.equal(first.input.getAttribute('value'), 'sel-list-ish', 'only whole ids change, not text that starts like one')
console.log('Copy ids: a copy gets its own ids and its parts point at them passed.')
