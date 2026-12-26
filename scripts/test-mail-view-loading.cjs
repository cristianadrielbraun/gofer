// While a message loads, the reader names the same header lines the message
// will have, so Express's header keeps its columns and height when it arrives:
// From, To, Date and Subject for a single message, and a Folder line instead
// of the subject in each message of a conversation.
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

function loading(row) {
  const mailView = {innerHTML: '', querySelector: () => null}
  const context = vm.createContext({
    window: {},
    document: {getElementById: id => (id === 'mail-view' ? mailView : null)},
    MAIL_VIEW_SKELETON_ICONS: {},
    mailListOnlyLayout: () => false,
    escapeHTML: value => String(value || ''),
    goferT: key => key.replace('js.mail.header.', ''),
    goferTn: (key, n) => key + ':' + n,
    getMailRowPreview: () => ({initials: 'AR', sender: 'Alex Rivera', subject: 'Lunch on Friday?', time: '2:57 PM'}),
  })
  vm.runInContext(slice('  function mailViewSkeletonIcon(', '  document.body.addEventListener("htmx:afterSettle"'), context)
  const trigger = {closest: selector => (selector.startsWith('.mail-list-item') ? {dataset: row} : null)}
  context.showMailViewLoading(trigger)
  return mailView.innerHTML
}

// The header's lines, each checked to follow its own name.
function lines(html) {
  const names = [...html.matchAll(/class="mail-view-field-label hidden" data-mail-field="(\w+)">([^<]+)</g)]
  const fields = [...html.matchAll(/class="mail-view-field[ "][^>]*data-mail-field="(\w+)"/g)].map(m => m[1])
  assert.deepEqual(names.map(m => m[1]), fields, 'every name has its line')
  names.forEach(m => assert.equal(m[2], m[1], 'and names that line'))
  return fields.join(' ')
}

const single = loading({hasThread: 'false', threadCount: '1'})
assert.equal(lines(single), 'from to date subject')
assert.ok(single.includes('mail-view-sender') && !single.includes('mail-view-thread-sender'))

const conversation = loading({hasThread: 'true', threadCount: '3'})
assert.equal(lines(conversation), 'subject ' + Array(3).fill('from to date folder').join(' '))
assert.equal(conversation.split('class="mail-view-thread-sender').length - 1, 3, 'each message has the header of a conversation')
assert.ok(!conversation.includes('"mail-view-sender'))

console.log('Mail view loading tests passed')
