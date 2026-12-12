const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// AI access comes back from each change as a new panel; settings.js opens
// the dialogs it holds rendered open.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/settings.js'), 'utf8')
const start = source.indexOf('// AI access comes back from each change as a new panel')
const end = source.indexOf('\n})', start) + 3
assert(start > 0 && end > start, 'Missing the AI access dialog hook')

const listeners = {}
const opened = []
let roots = []
const context = {
  document: {
    body: { addEventListener(name, callback) { (listeners[name] = listeners[name] || []).push(callback) } },
    querySelectorAll(selector) { assert.equal(selector, '#mcp-settings-panel [data-tui-dialog]'); return roots },
  },
  window: { tui: { dialog: { open(root) { opened.push(root.id) } } } },
}
vm.runInNewContext(source.slice(start, end), context)
assert.equal(listeners['htmx:afterSettle']?.length, 1, 'The hook listens for settled swaps')
const settle = () => listeners['htmx:afterSettle'][0]({})

function dialogRoot(id, initialOpen, open = false) {
  return {
    id,
    querySelector(selector) {
      assert.equal(selector, '[data-tui-dialog-content]')
      return { open, getAttribute(name) { return name === 'data-tui-dialog-initial-open' ? String(initialOpen) : null } }
    },
  }
}

roots = [dialogRoot('mcp-create-dialog', true), dialogRoot('mcp-token-revoke-t1', false)]
settle()
assert.deepEqual(opened, ['mcp-create-dialog'], 'Only the dialog rendered open opens')

roots = [dialogRoot('mcp-created-dialog', true, true)]
settle()
assert.deepEqual(opened, ['mcp-create-dialog'], 'A dialog already open is left alone')

context.window.tui = undefined
roots = [dialogRoot('mcp-created-dialog', true)]
settle()
assert.deepEqual(opened, ['mcp-create-dialog'], 'Before templui loads, nothing happens')

console.log('AI access dialogs: rendered-open ones open after a swap, others stay closed.')
