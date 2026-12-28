// A reply to a message sent to an address at one of the account's catch-all
// domains opens with that address as a one-time From; other replies keep
// the identity the server picked.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => source.slice(source.indexOf(start), source.indexOf(end))

const context = vm.createContext({
  composeAddress: (name, email) => name ? name + ' <' + email + '>' : email,
  composeAccountEmail: () => 'robin@example.test',
  composeDefaultFormat: () => 'html',
  composeDedupeAddresses: parts => parts.filter(Boolean).join(', '),
  composeNormalizeMessageID: id => id,
  _sanitizeComposeHTML: html => html,
  _composePlainToHTML: text => text,
  _escapeComposeHTML: text => String(text),
})
loadI18n(context, 'en')
vm.runInContext([
  slice('function composeQuoteAttribution(', 'function composeReferencesForReply('),
  slice('function composeReferencesForReply(', 'function focusComposePrefill('),
  source.slice(source.indexOf('function composeRecipientAddress('), source.indexOf('\n}\n', source.indexOf('function composeRecipientAddress(')) + 3),
].join('\n'), context)

const message = {
  account_id: 'a', subject: 'Your order', from_name: 'Store', from_email: 'store@example.net', date: 'D',
  to: 'orders@robin.example, friend@example.net', body: 'Shipped',
  one_time_from: {name: 'Robin Example', email: 'orders@robin.example'},
}

for (const mode of ['reply', 'reply-all', 'forward']) {
  const vals = context.composeValuesFromSource(message, mode)
  assert.equal(vals.one_time_from, '1', mode)
  assert.equal(vals.from_name, 'Robin Example', mode)
  assert.equal(vals.from_email, 'orders@robin.example', mode)
  assert.equal(vals.identity_id, '', mode)
}

const plain = context.composeValuesFromSource({...message, one_time_from: null, identity_id: 'sales'}, 'reply')
assert.equal(plain.one_time_from, '')
assert.equal(plain.from_email, '')
assert.equal(plain.identity_id, 'sales')

// A sender's address may hold a comma before its "@", in quotes. The reply
// goes to that one address, not to the two it looks like without them.
for (const [name, email, to] of [
  ['', 'sam@example.org, x@example.net', '"sam@example.org, x"@example.net'],
  ['Sam', 'sam@example.org, x@example.net', 'Sam <"sam@example.org, x"@example.net>'],
  ['', '"a b"@example.net', '"a b"@example.net'],
  ['', 'say "hi"@example.net', '"say \\"hi\\""@example.net'],
  ['Alex, Field', 'alex.field+shop@example.net', '"Alex, Field" <alex.field+shop@example.net>'],
  ['', 'josé@example.net', 'josé@example.net'],
]) {
  assert.equal(context.composeValuesFromSource({...message, one_time_from: null, from_name: name, from_email: email}, 'reply').to, to)
}

console.log('compose catch-all reply: ok')
