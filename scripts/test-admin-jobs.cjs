const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// The Jobs page fetches its lists again when a job changes, at most once a
// second, and waits while a Stop dialog is open (admin.js).
const source = fs.readFileSync(path.join(__dirname, '../assets/js/admin.js'), 'utf8')
const start = source.indexOf('// The Jobs page follows its jobs')
assert(start > 0, 'Missing the Jobs page hook')

const timers = []
const fetched = []
const listeners = {}
let dialogOpen = false
let closed = false
const list = { name: 'list' }
const root = {
  getAttribute(name) { assert.equal(name, 'data-admin-jobs-list-path'); return '/admin/system/jobs?list=1' },
  querySelector(selector) {
    assert.equal(selector, '[data-admin-jobs-list]')
    return list
  },
}
vm.runInNewContext(source.slice(start), {
  // An open Stop dialog has moved to the end of the page, out of the list.
  document: {
    readyState: 'complete',
    querySelector(selector) {
      if (selector === '[data-admin-job-stop-dialog][data-open]') return dialogOpen ? {} : null
      assert.equal(selector, '[data-admin-jobs]')
      return root
    },
  },
  window: {
    EventSource: true,
    htmx: { ajax(method, url, options) { fetched.push([method, url, options.target, options.swap]) } },
    addEventListener(name, callback) { if (name === 'pagehide') listeners.pagehide = callback },
  },
  EventSource: function (url) {
    assert.equal(url, '/api/admin/events')
    this.addEventListener = (name, callback) => { listeners[name] = callback }
    this.close = () => { closed = true }
  },
  setTimeout(callback, delay) { timers.push({ callback, delay }); return timers.length },
})
function runTimers() {
  const due = timers.splice(0)
  due.forEach((timer) => timer.callback())
}

// Several changes close together fetch the lists once, a second later.
listeners['admin-job']()
listeners['admin-job']()
assert.equal(timers.length, 1, 'Changes close together wait for one fetch')
assert.equal(timers[0].delay, 1000)
runTimers()
assert.deepEqual(fetched, [['GET', '/admin/system/jobs?list=1', list, 'outerHTML']])

// An open Stop dialog holds the fetch until it closes.
dialogOpen = true
listeners['admin-job']()
runTimers()
assert.equal(fetched.length, 1, 'An open dialog is not replaced')
assert.equal(timers.length, 1, 'The fetch waits for the dialog')
dialogOpen = false
runTimers()
assert.equal(fetched.length, 2, 'The fetch happens once the dialog has closed')

// Leaving the page closes the stream.
listeners.pagehide()
assert(closed, 'Leaving the page closes the stream')

console.log('admin jobs tests passed')
