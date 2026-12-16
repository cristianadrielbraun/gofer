const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// A rule's "For" field keeps All accounts alone (mailRuleAccountsChoice),
// and the form is drawn again once the list closes after a change, so its
// folder conditions offer the accounts chosen (setupMailRuleForm).
const settings = fs.readFileSync(path.join(__dirname, '../assets/js/settings.js'), 'utf8')
const start = settings.indexOf('function mailRuleAccountsChoice(')
const end = settings.indexOf('function sanitizeSignatureStyle(', start)
assert(start >= 0 && end > start)

const listeners = {}
const accounts = {
  value: 'all',
  matches: selector => selector === '[data-mail-rule-accounts]',
}
const body = {querySelector: selector => selector === '[data-mail-rule-accounts]' ? accounts : null}
// The chips field the list opens from, in the form, and one elsewhere.
const field = {closest: selector => selector === '[data-mail-rule-form-body]' ? body : null}
const elsewhere = {closest: () => null}
const redraws = []
const shown = []
const document = {
  addEventListener(name, listener) { (listeners[name] = listeners[name] || []).push(listener) },
}
const window = {
  htmx: {trigger(element, name) { redraws.push([element, name]) }},
  templ: {combobox: {showValue(input, values) { shown.push(values.join(',')); input.value = values.join(',') }}},
}
const context = vm.createContext({document, window, setTimeout: fn => fn()})
vm.runInContext(settings.slice(start, end) + '\nsetupMailRuleForm()', context)
const fire = (name, event) => { for (const listener of listeners[name] || []) listener(event) }
const pick = value => { accounts.value = value; fire('change', {target: accounts}) }
const closed = target => fire('combobox-open-change', {detail: {open: false}, target})

pick('all,work')
assert.equal(accounts.value, 'work', 'choosing an account clears All accounts')
pick('work,all')
assert.equal(accounts.value, 'all', 'choosing All accounts clears the accounts')
pick('')
assert.equal(accounts.value, 'all', 'choosing none goes back to All accounts')
shown.length = 0
pick('work,home')
assert.deepEqual(shown, [], 'accounts alone stay as they are')
redraws.length = 0

assert.equal(redraws.length, 0, 'the form is not drawn again while the list is open')
fire('combobox-open-change', {detail: {open: true}, target: field})
assert.equal(redraws.length, 0)
closed(field)
assert.deepEqual(redraws, [[body, 'mail-rule-rerender']], 'closing the list after a change draws the form again')
closed(field)
assert.equal(redraws.length, 1, 'closing it again without a change does nothing')
pick('work')
closed(elsewhere)
assert.equal(redraws.length, 1, 'other lists closing do nothing')
console.log('Rule accounts: All accounts stands alone, and the form is drawn again once the For list closes after a change.')
