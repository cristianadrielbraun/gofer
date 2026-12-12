const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')

// A mail action held back because a shared mailbox lacks the folder says so,
// offers no folder of the account's own to choose, and keeps the way around
// it, such as deleting for good. When the server names the mailbox, as on an
// IMAP account, it offers to choose one of that mailbox's folders, opening
// the folder roles at that mailbox.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('function missingFolderFromResponse(response) {')
const end = source.indexOf('function deleteMessage(', start)
assert(start >= 0 && end > start)

const toasts = []
const window = { location: { href: '' } }
const context = vm.createContext(loadI18n({ showGoferToast(toast) { toasts.push(toast) }, window }))
vm.runInContext(source.slice(start, end), context)
const response = value => ({ headers: { get: name => (name === 'X-Gofer-Missing-Folder' ? value : null) } })

assert.deepEqual({ ...context.missingFolderFromResponse(response('acc trash')) }, { account: 'acc', role: 'trash' })
const shared = context.missingFolderFromResponse(response('acc trash shared'))
assert.deepEqual({ ...shared }, { account: 'acc', role: 'trash', shared: true })
assert.equal(context.missingFolderFromResponse(response('acc trash other')), null)

context.showMissingFolderToast(shared, 'Not deleted', { secondaryActionLabel: 'Delete permanently', onSecondaryAction() {}, description: 'replaced' })
const toast = toasts.pop()
assert.equal(toast.description, 'This shared mailbox has no Trash folder. Its mail stays in the shared mailbox.')
assert.equal(toast.actionLabel, undefined, 'no folder of the account is offered')
assert.equal(toast.secondaryActionLabel, 'Delete permanently')

const choosable = context.missingFolderFromResponse(response('acc trash shared support@example.com'))
assert.deepEqual({ ...choosable }, { account: 'acc', role: 'trash', shared: true, mailbox: 'support@example.com' })
context.showMissingFolderToast(choosable, 'Not deleted')
const offered = toasts.pop()
assert.equal(offered.description, 'This shared mailbox has no Trash folder. Its mail stays in the shared mailbox.')
assert.equal(offered.actionLabel, 'Choose a Trash folder')
offered.onClick()
assert.equal(window.location.href, '/settings/accounts?folder_roles=acc&folder_roles_mailbox=support%40example.com')

context.showMissingFolderToast({ account: 'acc', role: 'trash' }, 'Not deleted')
assert.equal(toasts.pop().actionLabel, 'Choose a Trash folder')
// A message sent as a shared mailbox without a Sent folder says no copy was
// kept there, and offers to choose one where the server named the mailbox.
const sentStart = source.indexOf('function showMissingSentFolderToast(accountID, shared) {')
assert(sentStart >= 0)
vm.runInContext(source.slice(sentStart, source.indexOf('\n}\n', sentStart) + 3), context)
context.showMissingSentFolderToast('acc', 'support@example.com')
let sent = toasts.pop()
assert.equal(sent.description, 'This shared mailbox has no Sent folder, so no copy of the message was kept there.')
assert.equal(sent.actionLabel, 'Choose a Sent folder')
sent.onClick()
assert.equal(window.location.href, '/settings/accounts?folder_roles=acc&folder_roles_mailbox=support%40example.com')
context.showMissingSentFolderToast('acc', true)
sent = toasts.pop()
assert.equal(sent.description, 'This shared mailbox has no Sent folder, so no copy of the message was kept there.')
assert.equal(sent.actionLabel, undefined, 'no folder to choose where the server names them')
context.showMissingSentFolderToast('acc', '')
sent = toasts.pop()
assert.equal(sent.description, "This account has no Sent folder, so the message wasn't saved to one. Choose a Sent folder and Gofer will save it there.")
assert.equal(sent.actionLabel, 'Choose a Sent folder')
// The unified Spam's id is the junk role, with its own sentences; a role
// without any never shows its id.
context.showMissingFolderToast({ account: 'acc', role: 'spam', shared: true, mailbox: 'support@example.com' }, 'Not moved')
const spam = toasts.pop()
assert.equal(spam.description, 'This shared mailbox has no Spam folder. Its mail stays in the shared mailbox.')
assert.equal(spam.actionLabel, 'Choose a Spam folder')
for (const shared of [true, false]) {
  context.showMissingFolderToast({ account: 'acc', role: 'inbox', shared, mailbox: shared ? 'support@example.com' : undefined }, 'Not moved')
  const unknown = toasts.pop()
  assert.doesNotMatch(unknown.description, /inbox|\{role\}/, 'the role id is shown')
  assert.doesNotMatch(unknown.actionLabel, /inbox|\{role\}/, 'the role id is shown')
  assert.match(unknown.description, shared ? /^This shared mailbox is missing a folder/ : /^This account is missing a folder/)
}
console.log('shared missing folder: ok')
