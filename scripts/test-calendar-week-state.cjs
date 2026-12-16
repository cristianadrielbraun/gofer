const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
function helper(name) {
  const start = source.indexOf('function ' + name + '(')
  const end = source.indexOf('\n}', start)
  assert(start >= 0 && end > start, 'Missing helper: ' + name)
  return source.slice(start, end + 2)
}
function mockScroller() {
  const header = {offsetHeight: 104}
  const timeline = {style: {}}
  const grid = {style: {setProperty(name, value) { this[name] = value }}, querySelectorAll() { return [] }, querySelector(selector) { return selector === '[data-calendar-week-header]' ? header : timeline }}
  // The headers sit above the scroller, so all 696px of it is for the hours.
  return {dataset: {}, style: {}, clientHeight: 696, clientWidth: 990, offsetWidth: 1000, scrollTop: 0, scrollLeft: 0, grid, header}
}
let scroller = mockScroller()
const calendar = {
  dataset: {calendarMonth: '2026-10', calendarDate: '2026-10-01', calendarView: 'week', calendarPeriod: 'week:2026-09-28'},
  querySelector(selector) { return selector === '[data-calendar-week-scroll]' ? scroller : selector === '[data-calendar-week-grid]' ? scroller.grid : null },
  querySelectorAll() { return [] },
  hasAttribute() { return false },
}
const context = vm.createContext({clearTimeout() {}, document: {getElementById() { return calendar }}})
vm.runInContext('var _calendarWeekScrollState = null; var _calendarWeekZoom = 0; var _calendarVisibility = new Map();\n' +
  ['_calendarSourceIsVisible', '_calendarWeekAxis', '_calendarWeekMinutePosition', '_calendarWeekMinuteAtPosition', '_calendarWeekBlockLayout', '_calendarAllDayEventRows', 'layoutCalendarWeekAllDay', 'cancelCalendarWeekZoom', 'initializeCalendarWeekScroll', 'configureCalendarSyncRequest', 'calendarEventRequestCurrent', 'clearCalendarEventLoading'].map(helper).join('\n'), context)

const event = {detail: {parameters: {}}}
context.configureCalendarSyncRequest(event)
assert.deepEqual(event.detail.parameters, {month: '2026-10', view: 'week', date: '2026-10-01'})
context.initializeCalendarWeekScroll()
assert.equal(scroller.scrollTop, 0, 'New week should fit the screen without vertical scrolling')
scroller.scrollTop = 600
context.initializeCalendarWeekScroll()
assert.equal(scroller.scrollTop, 600, 'Unrelated swaps must not reset the timeline')
context._calendarWeekZoom = 3
context._calendarWeekScrollState = {period: 'week:2026-09-28', zoom: 3, top: 613, left: 250}
scroller = mockScroller()
context.initializeCalendarWeekScroll()
assert.equal(scroller.scrollTop, 613, 'Refresh should preserve vertical scroll')
assert.equal(scroller.scrollLeft, 250, 'Refresh should preserve horizontal scroll')
assert.equal(scroller.header.scrollLeft, 250, 'The headers must follow the hours sideways')
assert.equal(scroller.grid.style['--calendar-week-gutter'], '10px', "The headers' last column must cover the scrollbar's strip")
calendar.dataset.calendarPeriod = 'week:2026-10-05'
scroller = mockScroller()
context.initializeCalendarWeekScroll()
assert.equal(scroller.scrollTop, context._calendarWeekAxis(696, [], 3).offsets[7], 'A different zoomed week should get its own scroll state')
assert.equal(scroller.scrollLeft, 0)
scroller = {dataset: {}, clientHeight: 0, scrollTop: 0, scrollLeft: 0}
context.initializeCalendarWeekScroll()
assert.equal(scroller.dataset.calendarLayoutKey, undefined, 'Hidden mobile grid should wait until Back to week before restoring scroll')

for (const [property, variable] of [['goferCalendarSyncPeriod', '_calendarSyncRequest'], ['goferCalendarEventPeriod', '_calendarEventRequest']]) {
  const marker = source.indexOf('typeof xhr.' + property)
  const start = source.lastIndexOf('document.body.addEventListener("htmx:beforeSwap"', marker)
  const end = source.indexOf('\n})', marker)
  assert(marker > 0 && start > 0 && end > start, 'Missing stale response guard: ' + property)
  let guard
  context.document.body = {addEventListener(name, callback) { guard = callback }}
  vm.runInContext(source.slice(start, end + 3), context)
  const xhr = {[property]: 'week:2026-09-28'}
  context[variable] = xhr
  calendar.dataset.calendarPeriod = 'week:2026-09-28'
  const current = {detail: {xhr, shouldSwap: true}}
  guard(current)
  assert.equal(current.detail.shouldSwap, true)
  calendar.dataset.calendarPeriod = 'week:2026-10-05'
  const stale = {detail: {xhr, shouldSwap: true}}
  guard(stale)
  assert.equal(stale.detail.shouldSwap, false, 'Late response from another week must not replace the current one')
}
console.log('Calendar Week state: refresh parameters, scroll restoration, and stale-response guards passed.')

const links = ['day', '3day', 'workweek', 'week', 'month'].map(view => ({
  dataset: {calendarViewSwitch: view},
  attributes: {},
  setAttribute(name, value) { this.attributes[name] = value },
}))
// The view select's input: setting its value fires input, which makes the
// select show it.
const select = {value: 'month', events: [], dispatchEvent(event) { this.events.push(event.type + ':' + this.value) }}
context.Event = class { constructor(type) { this.type = type } }
context.document.querySelector = () => ({querySelectorAll() { return links }, querySelector() { return select }})
vm.runInContext('var _calendarViewSwitchRequest = null;\n' + helper('setCalendarViewSwitch') + '\n' + helper('handleCalendarViewSwitchResult'), context)
context.setCalendarViewSwitch('week')
assert.equal(select.value, 'week', 'The menu must show the view being loaded')
assert.deepEqual(select.events, ['input:week'], 'and tell the select, which redraws its label')
assert.equal(links[3].attributes['aria-current'], 'page')
assert.equal(links[4].attributes['aria-current'], 'false')
const switchXHR = {}
context._calendarViewSwitchRequest = switchXHR
context.handleCalendarViewSwitchResult({detail: {xhr: switchXHR, successful: true}})
assert.equal(select.value, 'week', 'A successful response must keep the new view')
calendar.dataset.calendarView = 'month'
context.handleCalendarViewSwitchResult({detail: {xhr: switchXHR, successful: false}})
assert.equal(select.value, 'month', 'Failed requests must restore the actual view')
assert.equal(links[4].attributes['aria-current'], 'page')
console.log('Calendar view menu: chosen view, current link, and failure recovery passed.')
