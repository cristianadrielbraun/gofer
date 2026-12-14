const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// The mail toolbar's Archive, Delete and Spam buttons change with the
// folder (Move to Inbox in Archive, Delete permanently in Trash, Not spam in
// Spam), and their tooltips say the same. A tooltip's text sits apart from
// its button while it shows, so it is found through the button's trigger.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (from, to) => {
  const start = source.indexOf(from)
  const end = source.indexOf(to, start) + to.length
  assert(start > 0 && end > start, 'Missing ' + from)
  return source.slice(start, end)
}

// A button inside a tooltip trigger, and the tooltip's text elsewhere.
const control = (tooltipAttribute, extra = {}) => {
  const text = {textContent: ''}
  const content = {querySelector: (selector) => (selector === '[' + tooltipAttribute + ']' ? text : null)}
  const trigger = {getAttribute: (name) => (name === 'data-templ-tooltip-trigger' ? 'tip-1' : null)}
  const button = {
    dataset: {}, classList: {toggle() {}}, attrs: {},
    setAttribute(name, value) { this.attrs[name] = value },
    getAttribute(name) { return this.attrs[name] ?? null },
    querySelector: () => null, querySelectorAll: () => [],
    closest: (selector) => (selector === '[data-templ-tooltip-trigger]' ? trigger : null),
    ...extra,
  }
  return {button, text, content}
}

const run = (code, globals) => {
  const context = {goferT: (key) => key, mailPermanentDeleteClasses: [], window: {}, ...globals}
  vm.runInNewContext(slice('function tooltipContentOf(element) {', '\n}\n') + code, context)
  return context
}

{
  const {button, text, content} = control('data-mail-archive-tooltip')
  const ctx = run(slice('function syncMailArchiveActionState() {', '\n}\n'), {
    document: {querySelector: (s) => (s === '[data-mail-selection-action="archive"]' ? button : null), getElementById: (id) => (id === 'tip-1' ? content : null)},
    mailFolderIsArchive: () => true, mailActionCurrentFolderID: () => 'archive',
  })
  ctx.syncMailArchiveActionState()
  assert.equal(text.textContent, 'js.mail.action.move_to_inbox', 'in Archive the tooltip says Move to Inbox')
}

{
  const {button, text, content} = control('data-mail-delete-tooltip')
  const ctx = run(slice('function syncMailDeleteActionState(folderID) {', '\n}\n') + slice('function syncMailSpamActionState(folderID) {', '\n}\n'), {
    document: {querySelector: (s) => (s === '[data-mail-selection-action="delete"]' ? button : null), querySelectorAll: () => [], getElementById: (id) => (id === 'tip-1' ? content : null)},
    mailFolderIsTrash: () => true, mailFolderIsSpam: () => false, mailActionCurrentFolderID: () => 'trash',
  })
  ctx.syncMailDeleteActionState('trash')
  assert.equal(text.textContent, 'js.mail.action.delete_permanently', 'in Trash the tooltip says Delete permanently')
}

{
  const {button, text, content} = control('data-mail-spam-tooltip')
  button.attrs['data-mail-not-spam-class'] = 'text-primary'
  const ctx = run(slice('function syncMailSpamActionState(folderID) {', '\n}\n'), {
    document: {querySelectorAll: (s) => (s === '[data-mail-spam-toggle]' ? [button] : []), getElementById: (id) => (id === 'tip-1' ? content : null)},
    mailFolderIsSpam: () => true,
  })
  ctx.syncMailSpamActionState('spam')
  assert.equal(text.textContent, 'js.mail.action.not_spam', 'in Spam the tooltip says Not spam')
}

console.log('Mail toolbar tooltips follow their buttons in Archive, Trash and Spam.')
