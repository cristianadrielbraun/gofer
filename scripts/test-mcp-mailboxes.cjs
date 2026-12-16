const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// While "All mailboxes" is ticked, the mailboxes under it are off;
// mcp-mailboxes.js turns them on and off as it changes, in its own chooser
// only.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/mcp-mailboxes.js'), 'utf8')
let onChange
const context = {
  document: {
    addEventListener(name, callback) { assert.equal(name, 'change'); onChange = callback },
  },
}
vm.runInNewContext(source, context)
assert.equal(typeof onChange, 'function', 'The script listens for changes')

function chooser() {
  const boxes = [{ disabled: true }, { disabled: true }]
  const root = {
    boxes,
    querySelectorAll(selector) { assert.equal(selector, '[data-mcp-mailbox]'); return boxes },
  }
  root.all = {
    checked: true,
    matches(selector) { return selector === '[data-mcp-mailbox-all]' },
    closest(selector) { assert.equal(selector, '[data-mcp-mailboxes]'); return root },
  }
  return root
}

const create = chooser()
const consent = chooser()
create.all.checked = false
onChange({ target: create.all })
assert.deepEqual(create.boxes.map((b) => b.disabled), [false, false], 'Unticking All turns the mailboxes on')
assert.deepEqual(consent.boxes.map((b) => b.disabled), [true, true], 'Another chooser is left alone')

create.all.checked = true
onChange({ target: create.all })
assert.deepEqual(create.boxes.map((b) => b.disabled), [true, true], 'Ticking All turns them off again')

const scope = { checked: false, matches() { return false }, closest() { throw new Error('not a chooser') } }
onChange({ target: scope })
onChange({ target: null })

console.log('AI access mailboxes: off while All mailboxes is ticked, on when it is not.')
