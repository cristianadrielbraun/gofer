// After a move, the toast says how many emails went where. A conversation's
// move counts the emails the Move dialog said would go, not "the
// conversation", since only its emails in one folder move.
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

const toasts = []
const context = vm.createContext({
  CSS: {escape: value => value},
  document: {querySelector: () => ({textContent: ' Projects '})},
  goferTn: (key, n, args) => key + ':' + n + (args ? ':' + args.folder : ''),
  showGoferToast: toast => toasts.push(toast.title),
})
vm.runInContext(slice('function showMailMovedToast(', 'function unarchiveThread(') + slice('function mailToAccountCount(', 'function openMessagesToAccount('), context)

context.showMailMovedToast([{id: '202', thread: true}], 'projects', 2)
context.showMailMovedToast([{id: '202', thread: true}], 'projects')
context.showMailMovedToast([{id: '202', thread: false}], 'projects', 0)
assert.deepEqual(toasts, [
  'js.mail.moved.emails_to:2:Projects',
  'js.mail.moved.threads_to:1:Projects',
  'js.mail.moved.emails_to:1:Projects',
], 'a counted conversation says its emails; without a count it stays a conversation')

console.log('Mail moved toast tests passed')
