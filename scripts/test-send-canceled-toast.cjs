const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('function showDeletedSendToast(')
const end = source.indexOf('function showMailActionSkippedToast(', start)
assert(start >= 0 && end > start)
const helper = source.slice(start, end)

const toasts = []
const context = vm.createContext({
  showGoferToast(toast) { toasts.push(toast) },
})
loadI18n(context)
vm.runInContext(helper, context)

context.showDeletedSendToast(null)
context.showDeletedSendToast({ sends_canceled: 0, sends_sending: 0 })
assert.equal(toasts.length, 0)

context.showDeletedSendToast({ sends_canceled: 1, sends_sending: 0 })
assert.equal(toasts.length, 1)
assert.equal(toasts[0].title, "The message won't be sent")

context.showDeletedSendToast({ sends_canceled: 3, sends_sending: 2 })
assert.equal(toasts.length, 3)
assert.equal(toasts[1].title, '2 messages are already being sent')
assert.equal(toasts[2].title, "3 messages won't be sent")

console.log('send canceled toast tests passed')
