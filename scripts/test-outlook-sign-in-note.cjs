const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// An Outlook account's Sync settings note asks it to sign in again when a
// watch reports that it has to, and goes away once one of its folders is
// watched. Another account's events leave it alone.
const page = fs.readFileSync(path.join(__dirname, '../assets/js/settings-page.js'), 'utf8')
const start = page.indexOf('function applyOutlookSignInNote(data) {')
const end = page.indexOf('function updateIdleLimitNotes(', start)
assert(start >= 0 && end > start)

const note = {hidden: true, dataset: {outlookSignInNote: 'work'}}
const other = {hidden: true, dataset: {outlookSignInNote: 'home'}}
const context = vm.createContext({
  document: {querySelectorAll: selector => selector === '[data-outlook-sign-in-note]' ? [note, other] : []},
})
vm.runInContext(page.slice(start, end), context)
const apply = data => vm.runInContext('applyOutlookSignInNote', context)(data)

apply({account_id: 'work', folder_id: 'inbox', effective_mode: 'polling', reason_code: 'connecting'})
assert.equal(note.hidden, true, 'a watch still connecting showed the note')

apply({account_id: 'work', folder_id: 'inbox', effective_mode: 'polling', reason_code: 'sign_in_required'})
assert.equal(note.hidden, false, 'a watch that has to sign in again left the note hidden')
assert.equal(other.hidden, true, "another account's note changed")

apply({account_id: 'work', folder_id: 'sent', effective_mode: 'polling', reason_code: 'connection_error'})
assert.equal(note.hidden, false, 'another failure hid the note')

apply({account_id: 'work', folder_id: 'inbox', effective_mode: 'idle', reason_code: ''})
assert.equal(note.hidden, true, 'a watched folder left the note showing')

apply({account_id: 'nowhere', folder_id: 'inbox', reason_code: 'sign_in_required'})
apply(null)
console.log('Outlook sign-in note checks passed')
