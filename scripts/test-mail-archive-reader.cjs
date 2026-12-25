// Archive in the reader: once done, a toast counts the emails that went and
// says which of the conversation's stayed. When the server refuses, the
// email stays open and a toast says why, instead of the reader clearing as
// if it had worked.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => {
  const from = source.indexOf(start)
  const to = source.indexOf(end, from)
  assert.ok(from >= 0 && to > from, 'found ' + start)
  return source.slice(from, to)
}

function setup(response) {
  const state = {toasts: [], cleared: 0, missing: []}
  const context = vm.createContext({
    window: {},
    document: {getElementById: id => (id === 'mail-view' ? {} : null)},
    mailAccountsWithoutArchive: () => [],
    missingFolderFromResponse: r => r.missing || null,
    showMissingFolderToast: missing => state.missing.push(missing),
    showDeletedSendToast() {},
    goferT: key => key,
    goferTn: (key, n) => key + ':' + n,
    showGoferToast: toast => state.toasts.push(toast),
    setMailViewEmpty: () => { state.cleared++ },
    refreshSidebarUnread() {},
    fetch: () => Promise.resolve(response),
  })
  vm.runInContext(slice('function archiveThread(', 'function deleteThread('), context)
  return {context, state}
}

const settle = () => new Promise(resolve => setTimeout(resolve, 0))

;(async () => {
  {
    const {context, state} = setup({ok: true, json: () => Promise.resolve({status: 'archived', count: 2, staying: 'The one in Sent stays where it is.'})})
    context.archiveThread('202', null, true)
    await settle()
    assert.equal(state.cleared, 1, 'the reader clears once archived')
    assert.equal(state.toasts.length, 1)
    assert.equal(state.toasts[0].title, 'js.mail.archived:2')
    assert.equal(state.toasts[0].description, 'The one in Sent stays where it is.')
    assert.equal(state.toasts[0].variant, 'success')
  }
  {
    const {context, state} = setup({ok: true, json: () => Promise.resolve({status: 'archived', count: 1, staying: ''})})
    context.archiveThread('202', null, false)
    await settle()
    assert.equal(state.toasts[0].title, 'js.mail.archived:1')
    assert.equal(state.toasts[0].description, undefined, 'nothing stayed, nothing to say')
  }
  {
    const {context, state} = setup({ok: false, status: 400, text: () => Promise.resolve('This conversation is already archived.\n')})
    context.archiveThread('202', null, true)
    await settle()
    assert.equal(state.cleared, 0, 'a refused archive leaves the email open')
    assert.equal(state.toasts.length, 1)
    assert.equal(state.toasts[0].title, 'js.mail.archive.thread_failed')
    assert.equal(state.toasts[0].description, 'This conversation is already archived.')
    assert.equal(state.toasts[0].variant, 'error')
  }
  {
    const {context, state} = setup({ok: false, status: 400, missing: {account: 'acc', role: 'archive'}, text: () => Promise.resolve('')})
    context.archiveThread('202', null, false)
    await settle()
    assert.equal(state.cleared, 0, 'without an Archive folder the email stays open')
    assert.equal(state.missing.length, 1, 'and the missing folder is named')
    assert.equal(state.toasts.length, 0)
  }
  // Move to inbox, in Local folders with no Inbox chosen: the server answers
  // that it moved nothing and names the folder. The email goes back in the
  // list, and the toast offers to choose one.
  for (const missing of [null, {account: 'local', role: 'inbox'}]) {
    const {context, state} = setup({ok: true, missing})
    const list = []
    Object.assign(context, {
      mailActionCurrentFolderID: () => 'archive',
      mailActionPayload: body => body,
      beginOptimisticMailRemoval: id => { list.push('taken out ' + id) },
      finishOptimisticMailRemoval: () => { list.push('gone') },
      restoreOptimisticMailRemoval: id => { list.push('back ' + id) },
      showMissingFolderToast: (folder, title) => state.missing.push(folder.role + ': ' + title),
    })
    context.window.mailRemovalBlocked = () => false
    vm.runInContext(slice('function unarchiveThread(', 'var moveDialogSelection'), context)
    context.unarchiveThread('202')
    await settle()
    assert.deepEqual(list, ['taken out 202', missing ? 'back 202' : 'gone'])
    assert.deepEqual(state.missing, missing ? ['inbox: js.mail.move.email_failed'] : [])
    assert.equal(state.toasts.length, 0)
  }
  // Not spam puts mail in the Inbox, so without one it couldn't be moved,
  // while Mark as spam needs a Spam folder.
  for (const [notSpam, role, title] of [[true, 'inbox', 'js.mail.move.email_failed'], [false, 'junk', 'js.mail.spam.failed']]) {
    const {context, state} = setup({ok: false, status: 400, missing: {account: 'local', role}})
    Object.assign(context, {
      mailActionCurrentFolderID: () => 'archive',
      mailActionPayload: body => body,
      showMissingFolderToast: (folder, title) => state.missing.push(folder.role + ': ' + title),
    })
    context.window.mailRemovalBlocked = () => false
    vm.runInContext(slice('function markSpamState(', '// The Labels dialog adds and removes labels'), context)
    context.markSpamState('202', notSpam, false)
    await settle()
    assert.deepEqual(state.missing, [role + ': ' + title])
  }
  console.log('Mail archive reader tests passed')
})().catch(err => { console.error(err); process.exit(1) })
