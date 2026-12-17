const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// Turning "Use as sender name" off in the account wizard shows the sender
// name field and lets the form send it; turning it back on hides it again,
// so the form no longer sends a name it doesn't use.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/settings-page.js'), 'utf8')
const match = source.match(/function toggleSenderNameChoice\([\s\S]*?\n}/)
assert(match, 'toggleSenderNameChoice is missing')
const context = {}
vm.runInNewContext(match[0], context)

const field = {disabled: true, focused: false, focus() { this.focused = true }}
const hidden = new Set(['hidden'])
const custom = {
  classList: {toggle(name, on) { if (on) hidden.add(name); else hidden.delete(name) }},
  querySelector: selector => selector === 'input[name="sender_name"]' ? field : null,
}
const choice = {querySelector: selector => selector === '[data-sender-name-custom]' ? custom : null}
const input = {closest: selector => selector === '[data-sender-name-choice]' ? choice : null}

context.toggleSenderNameChoice(input, false)
assert.equal(hidden.has('hidden'), false)
assert.equal(field.disabled, false)
assert.equal(field.focused, true)

context.toggleSenderNameChoice(input, true)
assert.equal(hidden.has('hidden'), true)
assert.equal(field.disabled, true)

// A switch outside a sender name choice is left alone.
context.toggleSenderNameChoice({closest: () => null}, false)
console.log('account sender name tests passed')
