const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// A tooltip that repeats a label in full (tooltip.TriggerWhenCut, used by
// folder picker rows and the signature list) opens on hover or focus only
// while the label is cut short: otherwise its trigger is turned off.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('// A tooltip that repeats a label in full')
const marker = 'document.addEventListener("focusin", syncTooltipWhenCut, true)'
const end = source.indexOf(marker, start) + marker.length
assert(start > 0 && end > start, 'Missing the WhenCut tooltip handler')

const listeners = {}
const document = {addEventListener(name, listener, capture) { listeners[name] = {listener, capture} }}
vm.runInNewContext(source.slice(start, end), {document})
assert.equal(listeners.pointerover.capture, true, 'it runs before the tooltip opens on hover')
assert.equal(listeners.focusin.capture, true, 'it runs before the tooltip opens on focus')

const tip = (event, ...widths) => {
  const trigger = {attributes: {}, toggleAttribute(name, on) { if (on) this.attributes[name] = ''; else delete this.attributes[name] },
    querySelectorAll(selector) { assert.equal(selector, '.truncate'); return widths.map(([scrollWidth, clientWidth]) => ({scrollWidth, clientWidth})) }}
  trigger.attributes['data-trigger-disabled'] = ''
  listeners[event].listener({target: {closest: selector => selector === '[data-tooltip-when-cut]' ? trigger : null}})
  return 'data-trigger-disabled' in trigger.attributes ? 'off' : 'on'
}
assert.equal(tip('pointerover', [80, 120], [200, 200]), 'off', 'a label that fits has no tooltip')
assert.equal(tip('pointerover', [80, 120], [340, 300]), 'on', 'a cut second line shows it')
assert.equal(tip('focusin', [400, 300]), 'on', 'a cut name shows it on focus too')
listeners.pointerover.listener({target: {closest: () => null}})

console.log('Cut-label tooltips: open only while the label is cut short.')
