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

// "Confirm change" works only once another level is chosen, and its
// confirm dialog shows the text for that level.
{
  const context = vm.createContext({})
  vm.runInContext(slice('function updateKeepContentForm(', '\n}\n') + '\n}', context)
  const confirm = { disabled: true }
  const texts = ['when_opened', 'days:90', 'all'].map(value => ({ hidden: true, getAttribute: () => value }))
  const form = {
    getAttribute: name => (name === 'data-saved-value' ? 'days:90' : null),
    querySelector: selector => (selector === '[data-keep-content-confirm]' ? confirm : null),
  }
  const root = { querySelectorAll: selector => (selector === '[data-keep-content-confirm-for]' ? texts : []) }
  const shown = () => texts.filter(text => !text.hidden).map(text => text.getAttribute())

  context.updateKeepContentForm(form, 'all', root)
  assert.equal(confirm.disabled, false, 'confirm stayed off for everything')
  assert.deepEqual(shown(), ['all'])

  context.updateKeepContentForm(form, 'when_opened', root)
  assert.equal(confirm.disabled, false, 'confirm stayed off for when opened')
  assert.deepEqual(shown(), ['when_opened'])

  context.updateKeepContentForm(form, 'days:90', root)
  assert.equal(confirm.disabled, true, 'the saved level could be confirmed')
}

// The progress asks again only while its dialog is open.
{
  let handler
  const context = vm.createContext({
    document: { body: { addEventListener(type, fn) { if (type === 'htmx:beforeRequest') handler = fn } } },
    window: { templ: { dialog: { isOpen: dialog => dialog.open } } },
  })
  vm.runInContext(slice('function sharedMailboxesPanelShown(', "document.body.addEventListener('htmx:beforeRequest', function(event) {\n  if (!event.target || event.target.id !== 'account-form')"), context)
  const dialog = { open: true }
  const progress = { hasAttribute: name => name === 'data-keep-content-progress', closest: () => dialog }
  const request = elt => {
    let prevented = false
    handler({ detail: { elt }, preventDefault() { prevented = true } })
    return prevented
  }
  assert.equal(request(progress), false, 'stopped while open')
  dialog.open = false
  assert.equal(request(progress), true, 'kept asking once closed')
}

// The dialog opens once the account menu has loaded it, and only then.
{
  const settings = fs.readFileSync(path.join(__dirname, '../assets/js/settings.js'), 'utf8')
  const from = '// Opens an account\'s Keep mail dialog'
  const start = settings.indexOf(from)
  assert(start >= 0, 'missing the Keep mail dialog opener')
  const end = settings.indexOf('\n})\n', start) + 4
  let handler
  const opened = []
  const context = vm.createContext({
    document: { addEventListener(type, fn) { if (type === 'htmx:afterSettle') handler = fn } },
    window: { templ: { dialog: { open: id => opened.push(id) } } },
    setTimeout: fn => fn(),
  })
  vm.runInContext(settings.slice(start, end), context)
  handler({ target: { querySelector: selector => (selector === '#keep-content-dialog' ? {} : null) } })
  assert.deepEqual(opened, ['keep-content-dialog'], 'loaded dialog not opened')
  handler({ target: { querySelector: () => null } })
  assert.deepEqual(opened, ['keep-content-dialog'], 'opened again after its form was saved')
}

console.log('keep content settings ok')
