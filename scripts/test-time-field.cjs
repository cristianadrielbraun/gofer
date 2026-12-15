// Checks components/timefield/timefield.js: what a typed time reads as, on
// either clock and in another language; that a time the list doesn't offer
// first shows as an item on top, before the combobox filters the list; and
// that once chosen it takes its place in the list, as the chosen item.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../components/timefield/timefield.js'), 'utf8')

// A small DOM with the selectors timefield.js uses.
class Text {
  constructor(text) { this.text = text; this.parentNode = null }
  get textContent() { return this.text }
  cloneNode() { return new Text(this.text) }
}

class Element {
  constructor(tag, attrs = {}, ...children) {
    this.tagName = tag.toUpperCase()
    this.attrs = { ...attrs }
    this.classes = (attrs.class || '').split(/\s+/).filter(Boolean)
    this.childNodes = []
    this.parentNode = null
    this.hidden = false
    this.value = attrs.value || ''
    children.forEach((c) => this.append(typeof c === 'string' ? new Text(c) : c))
  }
  get id() { return this.attrs.id || '' }
  set id(v) { this.attrs.id = v }
  get children() { return this.childNodes.filter((n) => n instanceof Element) }
  get firstElementChild() { return this.children[0] || null }
  get textContent() { return this.childNodes.map((n) => n.textContent).join('') }
  set textContent(t) { this.childNodes = [new Text(t)] }
  getAttribute(n) { return n in this.attrs ? this.attrs[n] : null }
  setAttribute(n, v) { this.attrs[n] = String(v) }
  removeAttribute(n) { delete this.attrs[n] }
  hasAttribute(n) { return n in this.attrs }
  detach(n) { if (n.parentNode) n.parentNode.childNodes.splice(n.parentNode.childNodes.indexOf(n), 1) }
  append(...nodes) { nodes.forEach((n) => { this.detach(n); n.parentNode = this; this.childNodes.push(n) }) }
  prepend(n) { this.detach(n); n.parentNode = this; this.childNodes.unshift(n) }
  insertBefore(n, ref) {
    if (!ref) return this.append(n)
    this.detach(n); n.parentNode = this
    this.childNodes.splice(this.childNodes.indexOf(ref), 0, n)
  }
  remove() { if (this.parentNode) this.detach(this); this.parentNode = null }
  cloneNode() {
    const copy = new Element(this.tagName.toLowerCase(), this.attrs)
    copy.hidden = this.hidden
    this.childNodes.forEach((c) => copy.append(c.cloneNode()))
    return copy
  }
  closest(selector) {
    for (let n = this; n instanceof Element; n = n.parentNode) if (n.matches(selector)) return n
    return null
  }
  // Compound selectors only: tag, .class, [attr] and [attr="value"].
  matches(selector) {
    const tag = selector.match(/^[a-z]+/)?.[0]
    if (tag && this.tagName !== tag.toUpperCase()) return false
    for (const [, cls] of selector.matchAll(/\.([\w-]+)/g)) if (!this.classes.includes(cls)) return false
    for (const [, name, value] of selector.matchAll(/\[([\w-]+)(?:="([^"]*)")?\]/g)) {
      if (!this.hasAttribute(name) || (value !== undefined && this.attrs[name] !== value)) return false
    }
    return true
  }
  descendants() {
    return this.children.flatMap((c) => (c.tagName === 'TEMPLATE' ? [c] : [c, ...c.descendants()]))
  }
  querySelectorAll(selector) {
    if (selector.startsWith(':scope > ')) return this.children.filter((c) => c.matches(selector.slice(9)))
    return this.descendants().filter((d) => d.matches(selector))
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null }
}

// A template's content is outside the document: querySelectorAll skips it.
function template(attrs, child) {
  const t = new Element('template', attrs)
  t.content = { firstElementChild: child }
  return t
}

function item(value, label) {
  return new Element('div', { id: 'start-times-option-' + value, 'data-slot': 'combobox-item', 'data-templ-value': value, 'aria-selected': 'false' },
    new Element('span', { class: 'truncate select-item-text' }, label),
    new Element('span', { 'aria-hidden': 'true', 'data-selected': '' }))
}

// clock "12h" or "24h", as goferDates writes times on it.
function setup(clock, am = 'AM', pm = 'PM') {
  const listeners = {}
  const clockTime = (h, m) => clock === '12h' ? (h % 12 || 12) + ':' + String(m).padStart(2, '0') + ' ' + (h >= 12 ? pm : am) : String(h).padStart(2, '0') + ':' + String(m).padStart(2, '0')
  const times = []
  for (let minutes = 0; minutes < 24 * 60; minutes += 15) times.push([Math.floor(minutes / 60), minutes % 60])
  const list = new Element('div', { 'data-slot': 'combobox-list' }, ...times.map(([h, m]) => item(String(h).padStart(2, '0') + ':' + String(m).padStart(2, '0'), clockTime(h, m))))
  const search = new Element('input', { role: 'combobox' })
  const popup = new Element('div', { id: 'start-times', 'data-slot': 'combobox-content', 'data-time-field-content': '' },
    new Element('div', {}, search),
    template({ 'data-time-field-typed': '' }, item('-', '')),
    list)
  const value = new Element('input', { name: 'start_time', 'data-time-field-input': 'start-times' })
  const trigger = new Element('button', { 'data-templ-combobox-anchor': 'start-times', 'data-templ-controls': 'start-times' })
  const shown = []
  const window = {
    goferT: (key) => ({ 'date.am': am, 'date.pm': pm })[key],
    goferDates: { clockTime },
    templ: { combobox: { showValue(el, v) { shown.push([el, v]) } } },
  }
  const context = vm.createContext({
    window, Element,
    document: {
      addEventListener(type, fn, capture) { listeners[type] = { fn, capture } },
      getElementById: (id) => (id === 'start-times' ? popup : null),
    },
  })
  vm.runInContext(source, context)
  const items = () => list.children
  // What the combobox does with the typed text after the field's listener:
  // its filter, then the first match highlighted.
  function type(text) {
    search.value = text
    assert.equal(listeners.input.capture, true, 'the typed item must be there before the combobox filters')
    listeners.input.fn({ target: search })
    const q = text.trim().toLowerCase()
    return items().filter((i) => (i.getAttribute('data-templ-label') || i.textContent.trim()).toLowerCase().includes(q))
  }
  function choose(item) {
    value.value = item.getAttribute('data-templ-value')
    listeners.change.fn({ target: value })
  }
  function open() { listeners['combobox-open-change'].fn({ target: trigger, detail: { open: true } }) }
  return { type, choose, open, items, shown }
}

// What typed text reads as. parse isn't exported: the typed item's value
// shows it.
function reads(clock, text, am, pm) {
  const f = setup(clock, am, pm)
  f.type(text)
  const typed = f.items().find((i) => i.hasAttribute('data-time-field-typed-item'))
  return typed ? typed.getAttribute('data-templ-value') : f.type(text)[0]?.getAttribute('data-templ-value') || ''
}

// 24-hour times, in the ways people type them.
for (const [text, want] of [['14:35', '14:35'], ['1435', '14:35'], ['14.35', '14:35'], ['14h35', '14:35'], ['935', '09:35'], ['9:07', '09:07'], ['23:59', '23:59']]) {
  assert.equal(reads('24h', text), want, text)
}
// 12-hour times, on either clock: AM or PM before or after, any case.
for (const [text, want] of [['2:35 pm', '14:35'], ['2:35PM', '14:35'], ['2:35 p.m.', '14:35'], ['12:10 am', '00:10'], ['12:10 pm', '12:10'], ['7p', '19:00']]) {
  assert.equal(reads('24h', text), want, text)
  assert.equal(reads('12h', text), want, text + ' on a 12-hour clock')
}
// The language's markers, before the time too.
assert.equal(reads('12h', '下午2:35', '上午', '下午'), '14:35')
assert.equal(reads('12h', '上午9:05', '上午', '下午'), '09:05')

// Not times: nothing is added, and nothing a filter would find.
for (const text of ['24:00', '14:60', '13 pm', '0 am', 'lunch', '1:2:3']) {
  const f = setup('24h')
  assert.deepEqual(f.type(text).map((i) => i.getAttribute('data-templ-value')), [], text)
}

{
  // A listed time the text finds first needs no item of its own.
  const f = setup('24h')
  const found = f.type('14:30')
  assert.equal(found[0].getAttribute('data-templ-value'), '14:30')
  assert.equal(f.items().some((i) => i.hasAttribute('data-time-field-typed-item')), false)

  // A time between the listed ones shows on top, labelled on the clock, and
  // the filter finds only it.
  const typed = f.type('1435')
  assert.equal(typed.length, 1)
  assert.equal(typed[0], f.items()[0])
  assert.equal(typed[0].getAttribute('data-templ-value'), '14:35')
  assert.equal(typed[0].querySelector('.select-item-text').textContent, '14:35')
  assert.equal(typed[0].id, 'start-times-option-typed', 'the typed item must not take a listed id')

  // Typing on changes the one typed item.
  assert.equal(f.type('14355').length, 0)
  f.type('14:3')
  assert.equal(f.items().filter((i) => i.hasAttribute('data-time-field-typed-item')).length, 0)
  f.type('1436')
  assert.equal(f.items().filter((i) => i.hasAttribute('data-time-field-typed-item')).length, 1)

  // Chosen, it takes its place between 14:30 and 14:45 and is the value.
  f.choose(f.items()[0])
  const values = f.items().map((i) => i.getAttribute('data-templ-value'))
  assert.equal(values.length, 97)
  assert.deepEqual(values.slice(values.indexOf('14:30'), values.indexOf('14:30') + 3), ['14:30', '14:36', '14:45'])
  const placed = f.items()[values.indexOf('14:36')]
  assert.equal(placed.hasAttribute('data-time-field-typed-item'), false)
  assert.equal(placed.hasAttribute('data-templ-label'), false, 'its label is its text again')
  assert.equal(placed.id, 'start-times-option-14:36')
  assert.deepEqual(f.shown.map(([el, v]) => [el.id, v]), [['start-times', '14:36']])
}

{
  // 2:30 finds 12:30 AM first on a 12-hour clock: the typed 2:30 AM goes on
  // top, so Enter gives what was typed; chosen, the listed one is the value.
  const f = setup('12h')
  const found = f.type('2:30')
  assert.equal(found[0].getAttribute('data-templ-value'), '02:30')
  assert.equal(found[0].hasAttribute('data-time-field-typed-item'), true)
  assert.equal(found[0].querySelector('.select-item-text').textContent, '2:30 AM')
  f.choose(found[0])
  assert.equal(f.items().length, 96, 'a listed time is not added twice')
  assert.deepEqual(f.shown.map(([, v]) => v), ['02:30'])
}

{
  // Another choice, or opening the list again, drops a typed time.
  const f = setup('24h')
  f.type('0907')
  f.choose(f.items().find((i) => i.getAttribute('data-templ-value') === '10:00'))
  assert.equal(f.items().length, 96)
  assert.deepEqual(f.shown, [], 'a listed choice is the combobox\'s own')
  f.type('0907')
  f.open()
  assert.equal(f.items().length, 96)
}

console.log('time field: ok')
