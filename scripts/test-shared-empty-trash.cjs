const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')

// A shared mailbox's Trash and Junk are Trash and Spam to the list toolbar,
// as the account's own are, and emptying one says it is emptied for everyone
// who uses the mailbox. The unified Trash says so only when the user chose
// to empty shared mailboxes' Trash with it.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (from, to) => {
  const start = source.indexOf(from)
  const end = source.indexOf(to, start)
  assert(start >= 0 && end > start, from)
  return source.slice(start, end)
}

const link = (id, role, shared) => ({
  getAttribute: name => (name === 'hx-get' ? '/folder/' + id : null),
  dataset: shared ? { folderRole: role, folderSharedRole: shared } : { folderRole: role },
})
const links = [link('own-trash', 'trash'), link('own-junk', 'junk'), link('support-trash', 'custom', 'trash'), link('support-junk', 'custom', 'junk'), link('support-inbox', 'custom', 'inbox')]
const settings = {}
const context = vm.createContext(loadI18n({
  document: { querySelectorAll: () => links },
  window: { GoferSettings: true },
  GoferSettings: { get: key => settings[key] },
}))
vm.runInContext(slice('var MAIL_DELETE_ALL = {', 'var mailPermanentDeleteClasses'), context)
const rolesStart = source.indexOf('function mailFolderRoles(folderID) {')
const rolesEnd = source.indexOf('\nfunction ', source.indexOf('function mailDeleteAllMessage(kind, folderID) {'))
assert(rolesStart >= 0 && rolesEnd > rolesStart)
vm.runInContext(source.slice(rolesStart, rolesEnd), context)

for (const id of ['trash', 'own-trash', 'support-trash']) assert.equal(context.mailFolderIsTrash(id), true, id)
for (const id of ['spam', 'own-junk', 'support-junk']) assert.equal(context.mailFolderIsSpam(id), true, id)
for (const id of ['support-inbox', 'unknown']) assert.equal(context.mailFolderIsTrash(id) || context.mailFolderIsSpam(id), false, id)

const own = "Every message and folder in Trash will be deleted permanently. This can't be undone."
assert.equal(context.mailDeleteAllMessage('trash', 'own-trash'), own)
assert.equal(context.mailDeleteAllMessage('trash', 'support-trash'), "Every message and folder in this shared mailbox's Trash will be deleted permanently, for everyone who uses the mailbox. This can't be undone.")
assert.equal(context.mailDeleteAllMessage('trash', 'trash'), own)
settings.shared_mailboxes_empty_with_unified = 'true'
assert.equal(context.mailDeleteAllMessage('trash', 'trash'), own, 'shared mail is not in the unified Trash')
settings.shared_mailboxes_in_unified = 'true'
assert.equal(context.mailDeleteAllMessage('trash', 'trash'), "Every message and folder in Trash will be deleted permanently, the shared mailboxes' Trash included, for everyone who uses them. This can't be undone.")
assert.equal(context.mailDeleteAllMessage('spam', 'support-junk'), 'Every message in Spam will be moved to Trash.')

console.log('shared empty trash: ok')
