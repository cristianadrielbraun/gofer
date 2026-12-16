const assert = require('node:assert/strict')
const fs = require('node:fs')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')
const source = fs.readFileSync(require('node:path').join(__dirname, '../assets/js/app.js'), 'utf8')
function fn(name) {
  const start = source.indexOf('function ' + name + '(')
  const end = source.indexOf('\n}', start)
  assert(start >= 0 && end > start)
  return source.slice(start, end + 2)
}
const aborts = [], events = []
let cleared = 0, focused = 0
const input = {value: '"Last, First" <first@example.com>, sec', disabled: false, dispatchEvent(event) { events.push(event.type) }, focus() { focused++ }}
const form = {querySelector(selector) { return selector === '[name="guests"]' ? input : {replaceChildren() { cleared++ }} }}
const runtime = vm.createContext({window: {htmx: {trigger(node, type) { aborts.push([node, type]) }}}, Event: class { constructor(type) { this.type = type } }})
loadI18n(runtime)
vm.runInContext(fn('updateCalendarGuestDropdown') + '\n' + fn('selectCalendarGuest'), runtime)
runtime.selectCalendarGuest({closest() { return form }, dataset: {calendarGuestValue: 'Second <second@example.com>'}})
assert.equal(input.value, '"Last, First" <first@example.com>, Second <second@example.com>, ')
assert.deepEqual(events, ['change'])
assert.equal(aborts[0][1], 'htmx:abort')
assert.equal(cleared, 1)
assert.equal(focused, 1)
input.disabled = true
runtime.selectCalendarGuest({closest() { return form }, dataset: {calendarGuestValue: 'Third <third@example.com>'}})
assert.equal(cleared, 1, 'busy forms must not modify invitees')

const dropdownCalls = [], attributes = {}
const option = {id: 'calendar-guest-first', dataset: {calendarGuestActive: 'false'}, setAttribute() {}, scrollIntoView() {}}
// v2's popup is the dropdown's content and carries the popover's id.
const root = {id: 'calendar-guests-dropdown', style: {}, contains() { return false }}
const content = root
const list = {querySelector() { return option }, querySelectorAll() { return [option] }}
const guestInput = {disabled: false, setAttribute(name, value) { attributes[name] = value }, removeAttribute(name) { delete attributes[name] }, getBoundingClientRect() { return {width: 384} }, closest() { return dropdownForm }}
const dropdownForm = {querySelector(selector) { return selector === '[name="guests"]' ? guestInput : selector === '#calendar-guests-dropdown' ? root : list }}
const dropdownDocument = {activeElement: guestInput}
const dropdownRuntime = vm.createContext({document: dropdownDocument, window: {templ: {popover: {open(target) { dropdownCalls.push(['open', target.id || target]) }, close(target) { dropdownCalls.push(['close', target.id || target]) }, isOpen() { return true }}}}})
loadI18n(dropdownRuntime)
vm.runInContext(fn('updateCalendarGuestDropdown') + '\n' + fn('handleCalendarGuestKeydown'), dropdownRuntime)
dropdownRuntime.updateCalendarGuestDropdown(dropdownForm)
assert.equal(content.style.width, '384px', 'dropdown must match the guest field width')
assert.equal(attributes['aria-expanded'], 'true')
let prevented = false
dropdownRuntime.handleCalendarGuestKeydown({key: 'ArrowDown', preventDefault() { prevented = true }}, guestInput)
assert.equal(prevented, true)
assert.equal(attributes['aria-activedescendant'], option.id)
dropdownRuntime.handleCalendarGuestKeydown({key: 'Escape', preventDefault() {}}, guestInput)
assert.equal(attributes['aria-expanded'], 'false')
assert.equal(attributes['aria-activedescendant'], undefined)
dropdownDocument.activeElement = null
dropdownRuntime.updateCalendarGuestDropdown(dropdownForm)
assert.equal(dropdownCalls.at(-1)[0], 'close', 'late results must not reopen an unfocused guest field')

let error = ''
const fields = {
  all_day: {checked: false}, repeat_frequency: {value: 'weekly'}, repeat_end: {value: 'never'}, guests: {value: 'guest@example.com', focus() { focused++ }},
  start_date: {value: '2026-10-25'}, end_date: {value: '2026-10-25'}, timezone: {value: 'Europe/Berlin'}, start_time: {value: '09:00'}, end_time: {value: '10:00'},
}
const recurrenceRuntime = vm.createContext({adjustCalendarCreateAllDayRange() {}, setCalendarCreateError(form, message) { error = message }})
loadI18n(recurrenceRuntime)
vm.runInContext(fn('validateCalendarCreatePickers'), recurrenceRuntime)
const repeatForm = {querySelector(selector) { const match = selector.match(/name="([^"]+)"/); return match ? fields[match[1]] : {focus() { focused++ }} }}
assert.equal(recurrenceRuntime.validateCalendarCreatePickers(repeatForm), true, 'meetings with guests can repeat')
assert.equal(error, '')
fields.repeat_end.value = 'until'
fields.repeat_until = {value: '2026-10-24'}
assert.equal(recurrenceRuntime.validateCalendarCreatePickers(repeatForm), false)
assert.match(error, /repeat end date/)
console.log('Calendar guests: quoted names, contact selection, stale suggestion cancellation, busy forms, and recurrence validation passed.')
