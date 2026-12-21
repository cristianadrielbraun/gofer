// When the runs keeping an account's mail that the person asked for end, one
// toast says how it went: everything kept, part of it, nothing to keep,
// only opened mail kept, or a failure.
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
  goferT: (key, args) => key + (args ? ':' + Object.values(args).join(',') : ''),
  goferTn: (key, n, args) => key + ':' + n + ':' + args.account,
  goferNumber: n => String(n),
  showGoferToast: toast => toasts.push(toast),
})
vm.runInContext(slice('function showKeptContentDoneToast(', 'function setupSSE('), context)

const done = data => {
  toasts.length = 0
  context.showKeptContentDoneToast(Object.assign({account_id: 'a1', account_name: 'Work'}, data))
  assert.equal(toasts.length, 1)
  return toasts[0]
}

let toast = done({keeps_ahead: true, kept: 1250, wanted: 1250})
assert.equal(toast.title, 'js.kept_content.done')
assert.equal(toast.description, 'js.kept_content.done_all:1250:Work')
assert.equal(toast.variant, 'success')
assert.equal(toast.id, 'kept-content-done-a1', 'one toast per account')

toast = done({keeps_ahead: true, kept: 1204, wanted: 1250})
assert.equal(toast.description, 'js.kept_content.done_some:1204,1250,Work')

toast = done({keeps_ahead: true, kept: 0, wanted: 0})
assert.equal(toast.description, 'js.kept_content.done_none:Work')

toast = done({keeps_ahead: false, removed: 30})
assert.equal(toast.title, 'js.kept_content.removed')
assert.equal(toast.description, 'js.kept_content.removed_detail:Work')

toast = done({keeps_ahead: true, kept: 10, wanted: 1250, stopped: true})
assert.equal(toast.title, 'js.kept_content.stopped')
assert.equal(toast.variant, 'error')

toast = done({keeps_ahead: true, failed: true})
assert.equal(toast.title, 'js.kept_content.failed')
assert.equal(toast.description, 'js.kept_content.failed_detail:Work')

assert.ok(source.includes('source.addEventListener("kept-content-done"'), 'the page listens for the event')

console.log('Kept content toast tests passed')
