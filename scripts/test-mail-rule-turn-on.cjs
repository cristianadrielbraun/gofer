const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// Turning on a rule on the age of mail opens a dialog that counts what it would
// change: right away from the list's switch, and after saving the rule, once
// the rule's own dialog is gone. A change made in a dialog draws the list again.
const settings = fs.readFileSync(path.join(__dirname, '../assets/js/settings.js'), 'utf8')
const start = settings.indexOf('function refreshMailRules(')
const end = settings.indexOf('// Conditions, groups and actions added', start)
assert(start >= 0 && end > start)

const listeners = {}
const requests = []
let dialog = null
const document = {
  body: {addEventListener(name, listener) { listeners[name] = listener }},
  getElementById: id => id === 'mail-rule-dialog-panel' && dialog ? {closest: () => dialog} : null,
}
const window = {htmx: {ajax(method, url, options) { requests.push([method, url, options.target]) }}}
vm.runInContext(settings.slice(start, end), vm.createContext({document, window, encodeURIComponent}))
const turnOn = id => listeners['mail-rule-turn-on']({detail: {id}})
const opened = id => ['GET', `/api/settings/rules/${id}/run?turn_on=1`, '#mail-rule-dialog-container']

turnOn('old-mail')
assert.deepEqual(requests.splice(0), [opened('old-mail')], 'with no dialog there, it opens right away')

let closed = null
let hidden = true
dialog = {closest: () => hidden ? {} : null, addEventListener(name, listener, options) { closed = [name, listener, options.once] }}
turnOn('old-mail')
assert.deepEqual(requests.splice(0), [opened('old-mail')], 'an earlier dialog that is closed is not waited for')
assert.equal(closed, null)

hidden = false
turnOn('news')
assert.deepEqual(requests, [], 'it waits while the rule dialog is still closing')
assert.equal(closed[0], 'dialog-close')
assert.equal(closed[2], true)
closed[1]()
assert.deepEqual(requests.splice(0), [opened('news')], 'and opens once that dialog is gone')

listeners['mail-rule-turn-on']({detail: {}})
assert.deepEqual(requests, [], 'an event without a rule does nothing')

listeners['mail-rules-refresh']()
assert.deepEqual(requests, [['GET', '/api/settings/rules/panel', '#mail-rules-panel']], 'the list is drawn again')
console.log('Turning on a rule on age: its dialog opens after the rule dialog is gone, and the list follows.')
