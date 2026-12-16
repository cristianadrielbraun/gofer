const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// The slider component (components/slider): its middle marks the value, a
// value the page wrote before the slider started is drawn when it starts,
// and setting it from outside fires no slider-change.
function sliderRoot(value) {
  const attrs = (initial) => ({
    attributes: {...initial},
    getAttribute(name) { return this.attributes[name] ?? null },
    setAttribute(name, v) { this.attributes[name] = String(v) },
    hasAttribute(name) { return name in this.attributes },
  })
  const input = {...attrs({'aria-valuenow': String(value)}), value: String(value)}
  const thumb = {...attrs({'data-index': '0'}), style: {}, querySelector(selector) { return selector === ':scope > input[type="range"]' ? input : null }}
  const range = {style: {}}
  const events = []
  const root = {
    ...attrs({'data-templ-min': '1', 'data-templ-max': '6', 'data-templ-step': '1', 'data-orientation': 'horizontal', 'data-templ-thumb-alignment': 'center'}),
    querySelector(selector) { return selector === '[data-slot="slider-range"]' ? range : null },
    querySelectorAll(selector) { return selector === '[data-slot="slider-thumb"]' ? [thumb] : [] },
    dispatchEvent(event) { events.push(event.type); return true },
  }
  return {root, thumb, input, range, events}
}
const slider = sliderRoot(2)
const registered = {}
const sliderWindow = {templ: {lifecycle: {register(selector, hooks) { registered[selector] = hooks }}}}
vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../components/slider/slider.js'), 'utf8'), {
  window: sliderWindow,
  document: {addEventListener() {}},
  Element: class {},
  CustomEvent: class { constructor(type, init) { this.type = type; Object.assign(this, init) } },
})
slider.input.setAttribute('aria-valuenow', '3')
registered['[data-slot="slider"]'].init(slider.root)
assert.equal(slider.thumb.style.left, 'calc(40.0000% - 0.00px)', 'A value written before the slider started must be drawn when it starts, centered on it')
assert.equal(slider.range.style.width, 'calc(40.0000% + 0.00px)', 'The fill must end at the thumb\'s middle')
sliderWindow.templ.slider.setValues(slider.root, [6])
assert.equal(slider.thumb.style.left, 'calc(100.0000% - 0.00px)', 'Setting the value must move the thumb')
assert.equal(slider.input.attributes['aria-valuenow'], '6')
assert.deepEqual(slider.events, [], 'Setting the value from outside must not fire slider-change')

// The calendar: moving the zoom slider zooms the hour grid to that level.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('// Dragging the zoom slider')
const end = source.indexOf('\n})\n', start)
assert(start >= 0 && end > start, 'Missing the zoom slider listener')
let inputListener = null
const zooms = []
let finished = 0
vm.runInNewContext('var CALENDAR_WEEK_ZOOM_LEVELS = 6\n' + source.slice(start, end + 3), {
  document: {addEventListener(type, listener) { if (type === 'slider-change') inputListener = listener }},
  finishCalendarNavigationTransition() { finished++ },
  setCalendarWeekZoom(zoom) { zooms.push(zoom) },
})
const zoomSlider = {}
function moved(value, inSlider = true) {
  inputListener({detail: {values: [value]}, target: {closest(selector) { return inSlider && selector === '[data-calendar-week-zoom-slider]' ? zoomSlider : null }}})
}
moved(2)
moved(0)
moved(7)
moved(1, false)
assert.deepEqual(zooms, [2, 1, 6], 'Only the zoom slider may zoom, only to one of its levels, and never to Fit')
assert.equal(finished, 3, 'Zooming must finish a running navigation slide first')

// The buttons: Fit is its own layout, and - and + step from the slider's level.
const clickStart = source.indexOf('document.addEventListener("click", function (event) {\n  var button = event.target.closest && event.target.closest("[data-calendar-week-zoom]")')
const clickEnd = source.indexOf('\n})\n', clickStart)
assert(clickStart >= 0 && clickEnd > clickStart, 'Missing the zoom button listener')
let clickListener = null
const buttons = vm.createContext({
  document: {addEventListener(type, listener) { if (type === 'click') clickListener = listener }},
  finishCalendarNavigationTransition() {},
  setCalendarWeekZoom(zoom) { buttons._calendarWeekZoom = zoom; if (zoom > 0) buttons._calendarWeekZoomLevel = zoom },
})
vm.runInContext('var CALENDAR_WEEK_ZOOM_LEVELS = 6; var _calendarWeekZoom = 0; var _calendarWeekZoomLevel = 2\n' + source.slice(clickStart, clickEnd + 3), buttons)
function press(action) {
  clickListener({target: {closest() { return {disabled: false, dataset: {calendarWeekZoom: action}} }}})
  return buttons._calendarWeekZoom
}
assert.equal(press('in'), 3, '+ from Fit must step up from the level the slider shows')
assert.equal(press('fit'), 0)
assert.equal(buttons._calendarWeekZoomLevel, 3, 'Fit must leave the slider where it was')
assert.equal(press('out'), 2, '- from Fit must step down from the level the slider shows')
assert.equal(press('out'), 1)
assert.equal(press('out'), 1, 'The lowest level is a zoom level, not Fit')

// Level 1 is the whole day in even hours; the levels after it only grow.
vm.runInContext(source.slice(source.indexOf('function _calendarWeekAxis('), source.indexOf('\n}', source.indexOf('function _calendarWeekAxis(')) + 2), buttons)
const heights = [1, 2, 3, 4, 5, 6].map(level => buttons._calendarWeekAxis(600, [{start: 600, end: 660}], level).height)
assert.equal(heights[0], 600, 'The lowest level must fit the whole day')
heights.slice(1).forEach((height, index) => assert.ok(height > heights[index], 'Each level must be larger than the one before'))
console.log('Calendar zoom slider: centered thumb, drawn on start, outside set, slider-driven zoom, Fit apart from the levels, and even level sizes passed.')
