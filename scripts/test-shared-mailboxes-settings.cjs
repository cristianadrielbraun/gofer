const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const page = fs.readFileSync(path.join(__dirname, '../assets/js/settings-page.js'), 'utf8')
function slice(from, to) {
  const start = page.indexOf(from)
  const end = page.indexOf(to, start + from.length)
  assert(start >= 0 && end > start, `missing ${from}`)
  return page.slice(start, end)
}

// A field used only for one choice of a setting, such as the custom prefix
// box, shows while that choice is chosen and hides for the others.
{
  const context = vm.createContext({})
  vm.runInContext(slice('function showFieldsForSetting(', '\n  document.addEventListener(\'change\''), context)
  const custom = { hidden: true, attrs: { 'data-shown-for-value': 'custom' } }
  const other = { hidden: false, attrs: { 'data-shown-for-value': 'name' } }
  for (const field of [custom, other]) field.getAttribute = name => field.attrs[name]
  let asked = ''
  const root = { querySelectorAll(selector) { asked = selector; return [custom, other] } }

  context.showFieldsForSetting(root, 'shared_mailboxes_prefix_mode', 'custom')
  assert.equal(asked, '[data-shown-for-setting="shared_mailboxes_prefix_mode"]')
  assert.equal(custom.hidden, false)
  assert.equal(other.hidden, true)

  context.showFieldsForSetting(root, 'shared_mailboxes_prefix_mode', 'none')
  assert.equal(custom.hidden, true)
  assert.equal(other.hidden, true)
}

// The shared mailboxes panel asks again only while its dialog is open; the
// dialog's other requests are left alone.
{
  let handler
  // v2's dialog script says whether a dialog is open.
  const context = vm.createContext({
    document: { body: { addEventListener(type, fn) { if (type === 'htmx:beforeRequest') handler = fn } } },
    window: { templ: { dialog: { isOpen: dialog => dialog.open } } },
  })
  vm.runInContext(slice('function sharedMailboxesPanelShown(', "document.body.addEventListener('htmx:beforeRequest', function(event) {\n  if (!event.target || event.target.id !== 'account-form')"), context)
  assert(handler, 'no request listener')
  const request = (elt) => {
    let prevented = false
    handler({ detail: { elt }, preventDefault() { prevented = true } })
    return prevented
  }
  const dialog = { open: true }
  const panel = { hasAttribute: name => name === 'data-shared-mailboxes-panel', closest: s => (s === '[data-slot="dialog-content"]' ? dialog : null) }
  assert.equal(request(panel), false, 'asked while open')
  dialog.open = false
  assert.equal(request(panel), true, 'kept asking once closed')
  const form = { hasAttribute: () => false, closest: () => dialog }
  assert.equal(request(form), false, 'stopped a request that is not the panel\'s')
  const outside = { hasAttribute: name => name === 'data-shared-mailboxes-panel', closest: () => null }
  assert.equal(request(outside), true, 'kept asking outside a dialog')
}

console.log('shared mailboxes settings ok')
