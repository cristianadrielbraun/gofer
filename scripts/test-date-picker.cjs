// Checks Gofer's additions to components/calendar/calendar.js and the date
// picker in components/datepicker/datepicker.js: the weekday headers come
// in the page's language from the user's first day of the week, the month
// and year menus (Gofer's select) follow the month shown and move it, a
// chosen day goes into the hidden field as YYYY-MM-DD and tells the form,
// a script that sets the field has the calendar show that date, and the
// picker's button shows the date in the user's format and closes the
// popover on a choice. The field and the menus stay the same elements
// through every render.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const calendarSource = fs.readFileSync(path.join(__dirname, '../components/calendar/calendar.js'), 'utf8')
const pickerSource = fs.readFileSync(path.join(__dirname, '../components/datepicker/datepicker.js'), 'utf8')

// A small DOM: nodes with attributes and children, the selectors the two
// scripts use (compound tag, [attr], [attr="value"], :first-child and
// :last-child, the child combinator, :scope and lists), and events that
// reach the document's listeners.
class Node {
  constructor() {
    this.parentNode = null
  }
  remove() {
    if (!this.parentNode) return
    const siblings = this.parentNode.childNodes
    siblings.splice(siblings.indexOf(this), 1)
    this.parentNode = null
  }
  replaceWith(node) {
    const parent = this.parentNode
    node.remove()
    parent.childNodes.splice(parent.childNodes.indexOf(this), 1, node)
    node.parentNode = parent
    this.parentNode = null
  }
}
Node.ELEMENT_NODE = 1
Node.TEXT_NODE = 3

class Text extends Node {
  constructor(data) {
    super()
    this.data = String(data)
  }
  get nodeType() { return Node.TEXT_NODE }
  get nodeName() { return '#text' }
  get textContent() { return this.data }
  cloneNode() { return new Text(this.data) }
}

function matchesCompound(el, compound, scope) {
  if (compound === ':scope') return el === scope
  const parts = compound.match(/^[a-z]+|\[[^\]]+\]|:first-child|:last-child/g)
  if (!parts || parts.join('') !== compound) throw new Error('unsupported selector ' + compound)
  return parts.every((part) => {
    if (part === ':first-child') return !!el.parentNode && el.parentNode.children[0] === el
    if (part === ':last-child') return !!el.parentNode && el.parentNode.children.at(-1) === el
    if (part[0] === '[') {
      const m = /^\[([\w-]+)(?:="([^"]*)")?\]$/.exec(part)
      return m[2] === undefined ? el.hasAttribute(m[1]) : el.getAttribute(m[1]) === m[2]
    }
    return el.tagName === part.toUpperCase()
  })
}

function matches(el, selector, scope) {
  return selector.split(/,\s*/).some((complex) => {
    const compounds = complex.trim().split(/\s*>\s*/)
    let node = el
    for (let i = compounds.length - 1; i >= 0; i--) {
      if (!(node instanceof Element) || !matchesCompound(node, compounds[i], scope)) return false
      node = node.parentNode
    }
    return true
  })
}

class Element extends Node {
  constructor(tagName, attrs = {}, children = []) {
    super()
    this.tagName = tagName.toUpperCase()
    this.attrs = new Map(Object.entries(attrs).map(([k, v]) => [k, String(v)]))
    this.childNodes = []
    this.append(...children)
    if ('value' in attrs) this.value = String(attrs.value)
  }
  get nodeType() { return Node.ELEMENT_NODE }
  get nodeName() { return this.tagName }
  get attributes() { return [...this.attrs].map(([name, value]) => ({ name, value })) }
  get children() { return this.childNodes.filter((n) => n instanceof Element) }
  get firstElementChild() { return this.children[0] || null }
  get previousElementSibling() {
    const siblings = this.parentNode.children
    return siblings[siblings.indexOf(this) - 1] || null
  }
  get parentElement() { return this.parentNode instanceof Element ? this.parentNode : null }
  get textContent() { return this.childNodes.map((n) => n.textContent).join('') }
  set textContent(text) {
    this.childNodes.slice().forEach((n) => n.remove())
    this.append(String(text))
  }
  get disabled() { return this.hasAttribute('disabled') }
  set disabled(on) { this.toggleAttribute('disabled', on) }
  getAttribute(name) { return this.attrs.has(name) ? this.attrs.get(name) : null }
  hasAttribute(name) { return this.attrs.has(name) }
  setAttribute(name, value) { this.attrs.set(name, String(value)) }
  removeAttribute(name) { this.attrs.delete(name) }
  toggleAttribute(name, force) {
    const on = force === undefined ? !this.attrs.has(name) : force
    if (on) this.attrs.set(name, '')
    else this.attrs.delete(name)
    return on
  }
  append(...nodes) {
    nodes.forEach((node) => {
      if (typeof node === 'string') node = new Text(node)
      node.remove()
      this.childNodes.push(node)
      node.parentNode = this
    })
  }
  cloneNode(deep) {
    const copy = new Element(this.tagName.toLowerCase(), Object.fromEntries(this.attrs))
    if (deep) copy.append(...this.childNodes.map((n) => n.cloneNode(true)))
    return copy
  }
  contains(node) {
    for (let n = node; n; n = n.parentNode) if (n === this) return true
    return false
  }
  descendants() {
    return this.children.flatMap((child) => [child, ...child.descendants()])
  }
  matches(selector) { return matches(this, selector, null) }
  closest(selector) {
    for (let n = this; n instanceof Element; n = n.parentNode) if (n.matches(selector)) return n
    return null
  }
  querySelector(selector) { return this.descendants().find((el) => matches(el, selector, this)) || null }
  querySelectorAll(selector) { return this.descendants().filter((el) => matches(el, selector, this)) }
  dispatchEvent(event) {
    event.target = this
    document.listeners.filter((l) => l.type === event.type).forEach((l) => l.fn(event))
    return !event.defaultPrevented
  }
}

class HTMLFormElement extends Element {}

class Event {
  constructor(type, init = {}) {
    this.type = type
    this.detail = init.detail
    this.defaultPrevented = false
  }
  preventDefault() { this.defaultPrevented = true }
  stopPropagation() {}
}
class CustomEvent extends Event {}

const document = {
  listeners: [],
  readyState: 'complete',
  addEventListener(type, fn) { this.listeners.push({ type, fn }) },
  createElement(tag) { return new Element(tag) },
}

// What the templates render (calendar.templ and datepicker.templ), cut down
// to the parts the scripts read.
const h = (tag, attrs = {}, ...children) => new Element(tag, attrs, children)

function calendarRoot({ weekStart = '1', selected = '', start = '', end = '' } = {}) {
  const template = h('template')
  template.content = h('div', {},
    h('nav', {}, h('button', { type: 'button' }), h('button', { type: 'button' })),
    h('span', { class: 'rdp-caption_label' }),
    h('span', { class: 'rdp-dropdown_root' }),
    h('svg'),
    h('button', { type: 'button', class: 'rdp-day_button' }),
  )
  const menu = (marker, value) => h('div', { 'data-slot': 'select' },
    h('button', { type: 'button', 'data-slot': 'select-trigger' }),
    h('input', { [marker]: '', value }),
  )
  const attrs = {
    'data-slot': 'calendar',
    'data-mode': 'single',
    'data-required': 'true',
    'data-templ-caption-layout': 'dropdown',
    'data-templ-show-outside-days': 'false',
    'data-templ-week-starts-on': weekStart,
    'data-templ-weekday-names': JSON.stringify(['dom', 'lun', 'mar', 'mié', 'jue', 'vie', 'sáb']),
    // The script's locale differs from the page's names, so the test sees
    // that the headers take the names given.
    'data-templ-locale': 'en',
  }
  if (selected) {
    attrs['data-templ-selected'] = JSON.stringify(selected)
    attrs['data-templ-default-month'] = selected
  }
  if (start) attrs['data-templ-start-month'] = start
  if (end) attrs['data-templ-end-month'] = end
  return h('div', attrs,
    template,
    h('input', { type: 'hidden', name: 'due_date', value: selected, 'data-templ-calendar-input': '', 'data-templ-keep': '' }),
    // templ writes white space between some elements.
    ' ',
    h('nav', { 'data-slot': 'calendar-caption', 'data-templ-keep': '' },
      h('button', { type: 'button', 'aria-label': 'Mes anterior' }),
      h('div', {}, menu('data-templ-calendar-month', ''), menu('data-templ-calendar-year', '')),
      h('button', { type: 'button', 'aria-label': 'Mes siguiente' }),
    ),
  )
}

let init = null
const closed = []
const shown = []
const context = {
  document, Node, Element, Text, HTMLFormElement, Event, CustomEvent, Intl, Date, JSON, Math, Number, String, Array, Map, Object,
  queueMicrotask,
  console,
}
context.window = context
context.templ = {
  lifecycle: { register(selector, handlers) { if (selector === '[data-slot="calendar"]') init = handlers.init } },
  popover: { close(content) { closed.push(content) } },
}
// Gofer's date helper writes the user's format, here dd/mm/yyyy.
context.goferDates = {
  date(date, zone) {
    shown.push(zone)
    const two = (n) => String(n).padStart(2, '0')
    return two(date.getUTCDate()) + '/' + two(date.getUTCMonth() + 1) + '/' + date.getUTCFullYear()
  },
}
vm.createContext(context)
vm.runInContext(calendarSource, context)
vm.runInContext(pickerSource, context)
assert.ok(init, 'calendar.js registers its root with the lifecycle')

function mount(root) {
  init(root)
  return root
}
const field = (root) => root.querySelector('[data-templ-calendar-input]')
const monthMenu = (root) => root.querySelector('[data-templ-calendar-month]')
const yearMenu = (root) => root.querySelector('[data-templ-calendar-year]')
const weekdays = (root) => root.querySelectorAll('th').map((th) => th.textContent)
const day = (root, iso) => root.querySelectorAll('td').find((td) => td.getAttribute('data-day') === iso)
const click = (el) => el.dispatchEvent(new Event('click'))
function listen(type) {
  const seen = []
  document.addEventListener(type, (e) => seen.push(e.target))
  return seen
}

// Weekday headers: the page's names, from the user's first day.
assert.deepEqual(weekdays(mount(calendarRoot({ weekStart: '1' }))), ['lun', 'mar', 'mié', 'jue', 'vie', 'sáb', 'dom'])
assert.deepEqual(weekdays(mount(calendarRoot({ weekStart: '0' }))), ['dom', 'lun', 'mar', 'mié', 'jue', 'vie', 'sáb'])
assert.deepEqual(weekdays(mount(calendarRoot({ weekStart: '6' }))), ['sáb', 'dom', 'lun', 'mar', 'mié', 'jue', 'vie'])

// The menus show the chosen date's month; the field keeps its date.
const root = mount(calendarRoot({ selected: '2026-10-02', start: '2026-09-01', end: '2027-12-01' }))
const input = field(root)
const caption = root.querySelector('[data-slot="calendar-caption"]')
assert.equal(monthMenu(root).value, '9')
assert.equal(yearMenu(root).value, '2026')
assert.equal(input.value, '2026-10-02')
assert.equal(day(root, '2026-10-02').getAttribute('data-selected'), 'true')
// Only the month's own days show.
assert.equal(day(root, '2026-09-30').getAttribute('data-hidden'), 'true')

// A chosen day goes into the field as YYYY-MM-DD and tells the form.
const inputs = listen('input')
const changes = listen('change')
const selects = listen('calendar-select')
click(day(root, '2026-10-15').querySelector('button'))
assert.equal(input.value, '2026-10-15')
assert.ok(inputs.includes(input), 'a choice fires input on the field')
assert.ok(changes.includes(input), 'a choice fires change on the field')
assert.ok(selects.includes(root), 'calendar-select still fires')
assert.equal(day(root, '2026-10-15').getAttribute('data-selected'), 'true')

// The previous month button moves the menus, and is off at the first month.
const [previous, , next] = caption.children
click(previous)
assert.equal(monthMenu(root).value, '8')
assert.equal(previous.getAttribute('aria-disabled'), '')
click(previous)
assert.equal(monthMenu(root).value, '8', 'no month before the first')
click(next)
assert.equal(monthMenu(root).value, '9')
assert.equal(previous.hasAttribute('aria-disabled'), false)

// A choice in the year menu shows that year's month.
yearMenu(root).value = '2027'
yearMenu(root).dispatchEvent(new Event('change'))
assert.ok(day(root, '2027-10-01'), 'the year menu moves the calendar to October 2027')
assert.equal(monthMenu(root).value, '9')
// A choice in the month menu too.
monthMenu(root).value = '0'
monthMenu(root).dispatchEvent(new Event('change'))
assert.ok(day(root, '2027-01-04'), 'the month menu moves the calendar to January 2027')

// A script that sets the field and fires input has the calendar show that
// date and its month.
input.value = '2026-12-24'
input.dispatchEvent(new Event('input'))
assert.equal(day(root, '2026-12-24').getAttribute('data-selected'), 'true')
assert.equal(monthMenu(root).value, '11')
assert.equal(yearMenu(root).value, '2026')

// The page can rule out days it works out itself, such as the past in the
// user's time zone; they stay ruled out through later renders.
context.templ.calendar.setDisabled(root, { before: '2026-12-10' })
assert.equal(day(root, '2026-12-09').querySelector('button').disabled, true)
assert.equal(day(root, '2026-12-10').querySelector('button').disabled, false)
click(day(root, '2026-12-09').querySelector('button'))
assert.equal(input.value, '2026-12-24', 'a ruled-out day is not chosen')
click(next)
click(previous)
assert.equal(day(root, '2026-12-09').querySelector('button').disabled, true)

// The field and the menus are still the elements the page was given, in
// their places after the template.
assert.equal(root.childNodes[1], input)
assert.equal(root.childNodes[3], caption)
assert.equal(root.querySelectorAll('[data-templ-calendar-input]').length, 1)
assert.equal(root.querySelectorAll('[data-slot="calendar-caption"]').length, 1)

// The date picker: the button shows the field's date in the user's format,
// and a choice closes the popover.
const calendar = calendarRoot({ selected: '2026-10-02', start: '1900-01-01', end: '2100-12-01' })
const content = h('div', { 'data-slot': 'popover-content' }, calendar)
const value = h('span', { 'data-slot': 'date-picker-value', 'data-templ-placeholder': 'Elige una fecha' }, '02/10/2026')
const picker = h('div', { 'data-slot': 'date-picker' }, h('button', { 'data-slot': 'date-picker-trigger' }, value), content)
mount(calendar)
click(day(calendar, '2026-10-20').querySelector('button'))
assert.equal(field(calendar).value, '2026-10-20')
assert.equal(value.textContent, '20/10/2026')
assert.equal(value.hasAttribute('data-placeholder'), false)
assert.deepEqual(shown, ['UTC'], 'the date is written as the day it is, in UTC')
assert.deepEqual(closed, [content])

// Emptied by a script, it shows its placeholder.
field(calendar).value = ''
field(calendar).dispatchEvent(new Event('input'))
assert.equal(value.textContent, 'Elige una fecha')
assert.equal(value.hasAttribute('data-placeholder'), true)
assert.equal(calendar.querySelectorAll('td').filter((td) => td.hasAttribute('data-selected')).length, 0)
assert.ok(picker)

console.log('date picker tests passed')
