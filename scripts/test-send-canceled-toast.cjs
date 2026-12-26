const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('function showDeletedSendToast(')
const end = source.indexOf('// A batch of mail actions that skipped mail', start)
assert(start >= 0 && end > start)
const helper = source.slice(start, end)

const toasts = []
const context = vm.createContext({
  showGoferToast(toast) { toasts.push(toast) },
})
loadI18n(context)
let sidebarRefreshes = 0
context.window = Object.assign(context.window || {}, { goferRefreshMailSidebarBody() { sidebarRefreshes++ } })
vm.runInContext(helper, context)

context.showDeletedSendToast(null)
context.showDeletedSendToast({ sends_canceled: 0, sends_sending: 0 })
context.showDeletedSendToast({ sends_canceled: 0, sends_sending: 1 })
assert.equal(toasts.length, 1)
assert.equal(sidebarRefreshes, 0)
toasts.length = 0

// The sidebar's Scheduled count goes down with a send that was called off.
context.showDeletedSendToast({ sends_canceled: 1, sends_sending: 0 })
assert.equal(toasts.length, 1)
assert.equal(toasts[0].title, "The message won't be sent")
assert.equal(sidebarRefreshes, 1)

context.showDeletedSendToast({ sends_canceled: 3, sends_sending: 2 })
assert.equal(toasts.length, 3)
assert.equal(toasts[1].title, '2 messages are already being sent')
assert.equal(toasts[2].title, "3 messages won't be sent")

// A send that was cut off may already have gone out, so it never says that
// the message won't be sent.
toasts.length = 0
context.showDeletedSendToast({ sends_canceled: 0, sends_sending: 0, sends_uncertain: 1 })
assert.deepEqual(toasts.map(toast => toast.title), ['The message may already have been sent'])

// Several requests' answers add up; one without counts changes nothing.
const sum = {}
context.addDeletedSends(sum, { updated: 200, sends_canceled: 1 })
context.addDeletedSends(sum, null)
context.addDeletedSends(sum, { sends_canceled: 2, sends_uncertain: 1 })
assert.deepEqual(sum, { sends_canceled: 3, sends_sending: 0, sends_uncertain: 1 })

console.log('send canceled toast tests passed')
