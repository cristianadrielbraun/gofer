const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// The folder roles dialog opened for a shared mailbox, as from its row in the
// shared mailboxes dialog or a refusal for want of its folder, brings that
// mailbox's roles into view and focuses its first one. Opened for none, or
// for one it doesn't show, it leaves the dialog as it is.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/settings.js'), 'utf8')
const start = source.indexOf('function focusFolderRolesMailbox(root) {')
const end = source.indexOf('\n}\n', start) + 3
assert(start >= 0 && end > start)
const context = vm.createContext({})
vm.runInContext(source.slice(start, end), context)

function element(attrs, children = []) {
  const el = {
    attrs, children, scrolled: null, focused: false,
    getAttribute: name => (name in attrs ? attrs[name] : null),
    scrollIntoView(options) { el.scrolled = options },
    focus() { el.focused = true },
    querySelector(selector) { return el.querySelectorAll(selector)[0] || null },
    querySelectorAll(selector) {
      const found = []
      const walk = node => node.children.forEach(child => {
        if (child.matches(selector)) found.push(child)
        walk(child)
      })
      walk(el)
      return found
    },
    matches(selector) {
      return selector.split(',').map(s => s.trim()).some(s => {
        if (s === 'button') return attrs.tag === 'button'
        const attr = s.match(/^\[([\w-]+)\]$/)
        return attr ? attr[1] in attrs : false
      })
    },
  }
  return el
}

function dialog(focus) {
  const ownPicker = element({ tag: 'button' })
  const supportPicker = element({ tag: 'button' })
  const support = element({ 'data-folder-roles-mailbox': 'support@example.com' }, [supportPicker])
  const sales = element({ 'data-folder-roles-mailbox': 'sales@example.com' }, [element({ tag: 'button' })])
  const panelAttrs = { 'data-folder-roles-panel': '' }
  if (focus) panelAttrs['data-folder-roles-focus'] = focus
  const panel = element(panelAttrs, [ownPicker, sales, support])
  return { root: element({}, [panel]), ownPicker, support, supportPicker, sales }
}

let d = dialog('support@example.com')
context.focusFolderRolesMailbox(d.root)
assert.deepEqual({ ...d.support.scrolled }, { block: 'start' })
assert.equal(d.supportPicker.focused, true)
assert.equal(d.sales.scrolled, null)
assert.equal(d.ownPicker.focused, false)

for (const focus of ['', 'gone@example.com']) {
  d = dialog(focus)
  context.focusFolderRolesMailbox(d.root)
  assert.equal(d.support.scrolled, null)
  assert.equal(d.sales.scrolled, null)
  assert.equal(d.ownPicker.focused || d.supportPicker.focused, false)
}

// Account group dialogs share the settle listener. Only a folder roles
// dialog should move focus to the requested mailbox.
const roles = source.indexOf('focusFolderRolesMailbox(e.target)')
const listener = source.lastIndexOf('document.addEventListener("htmx:afterSettle"', roles)
const after = source.indexOf('\n})', roles)
assert(listener >= 0 && after > listener)
let settle
const opened = []
context.document = { addEventListener(type, fn) { settle = fn } }
context.window = { tui: { dialog: { open(id) { opened.push(id) } } } }
context.setTimeout = fn => fn()
vm.runInContext(source.slice(listener, after + 3), context)
for (const id of ['account-group-dialog', 'move-account-group-dialog', 'add-group-accounts-dialog', 'folder-roles-dialog']) {
  const { root, supportPicker } = dialog('support@example.com')
  const query = root.querySelector
  root.querySelector = selector => selector === '#' + id ? root : query(selector)
  settle({ target: root })
  assert.deepEqual(opened.splice(0), [id])
  assert.equal(supportPicker.focused, id === 'folder-roles-dialog')
}
console.log('folder roles focus: ok')
