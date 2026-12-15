// Checks mail-card-layout.js's drag layer: a field dragged in the card
// layout dialog is drawn in a layer of the dialog. The dialog is v2's,
// whose element carries the id and holds the content itself.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/mail-card-layout.js'), 'utf8')
function slice(name) {
  const start = source.indexOf('    function ' + name + '(')
  assert(start >= 0, name + ' was not found')
  const end = source.indexOf('\n    }\n', start) + 7
  return source.slice(start, end)
}

const created = []
const context = vm.createContext({
  document: {
    createElement(tag) {
      const element = {tag, attributes: {}, className: '', setAttribute(name, value) { this.attributes[name] = value }}
      created.push(element)
      return element
    },
  },
})
vm.runInContext(slice('dialogContent') + slice('ensureDragLayer'), context)

// The dialog as v2 draws it: no inner dialog element, only its own children.
const children = []
const dialog = {
  id: 'mail-card-layout-dialog',
  querySelector(selector) {
    if (selector === ':scope > .mail-card-layout-drag-layer') return children.find(child => child.className === 'mail-card-layout-drag-layer') || null
    return null
  },
  appendChild(child) { children.push(child) },
}

const layer = context.ensureDragLayer(dialog)
assert(layer, 'the dialog gets a drag layer')
assert.equal(layer.className, 'mail-card-layout-drag-layer')
assert.equal(layer.attributes['aria-hidden'], 'true', 'hidden from screen readers')
assert.deepEqual(children, [layer], 'in the dialog itself')
assert.equal(context.ensureDragLayer(dialog), layer, 'and only one')
assert.equal(context.ensureDragLayer(null), null, 'no dialog, no layer')
console.log('Card layout dialog: the drag layer goes in the dialog itself passed.')

// The card fields' tooltip places itself and is shown by CSS: the markers
// the script sets (data-open while shown, data-tooltip-arrow on its arrow)
// must be the ones input.css shows and draws it by, and it must not be a v2
// tooltip, which v2's tooltip script would take up.
const css = fs.readFileSync(path.join(__dirname, '../assets/css/input.css'), 'utf8')
assert(source.includes('tooltip.setAttribute("data-open", "")'), 'the script marks the shown tooltip data-open')
assert(css.includes('.mail-card-layout-tooltip[data-open] {'), 'input.css shows it by data-open')
assert(source.includes('arrow.setAttribute("data-tooltip-arrow", "")'), 'its arrow is data-tooltip-arrow')
assert(css.includes('.mail-card-layout-tooltip > [data-tooltip-arrow] {'), 'input.css draws that arrow')
assert(!/data-slot[^\n]*tooltip-content/.test(source), 'not a v2 tooltip')
assert(!/data-tui-popover/.test(source + css.slice(css.indexOf('.mail-card-layout-tooltip {'), css.indexOf('.mail-card-layout-help-trigger'))), 'no old popover markers')
console.log('Card layout dialog: the field tooltip shows by the markers input.css uses passed.')
