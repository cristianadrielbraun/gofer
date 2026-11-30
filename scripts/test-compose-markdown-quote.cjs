// A reply or forward in Markdown quotes the message as it was written:
// what looks like Markdown in it is escaped, so it isn't formatted when
// sent, while its own older quotes stay quotes and its indents stay indents.
// In HTML and plain text the quote stays as it was.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => {
  const from = source.indexOf(start)
  assert.ok(from >= 0, `${start} is missing`)
  const to = source.indexOf(end, from)
  assert.ok(to > from, `${end} is missing`)
  return source.slice(from, to)
}

let format = 'markdown'
const context = vm.createContext({
  composeAddress: (name, email) => name ? name + ' <' + email + '>' : email,
  composeAccountEmail: () => 'me@example.com',
  composeDefaultFormat: () => format,
  composeDedupeAddresses: parts => parts.filter(Boolean).join(', '),
  composeNormalizeMessageID: id => id,
  composeSourceBodyHTML: msg => msg.html_body,
  _escapeComposeHTML: text => String(text),
})
loadI18n(context, 'en')
vm.runInContext([
  slice('function _composeMarkdownText(', 'function _composeMarkdownWrap('),
  slice('function composeQuoteAttribution(', 'function composeSourceRemoteAllowed('),
  slice('function composeReplyHTML(', 'function focusComposePrefill('),
  source.slice(source.indexOf('function composeRecipientAddress('), source.indexOf('\n}\n', source.indexOf('function composeRecipientAddress(')) + 3),
].join('\n'), context)

const message = {
  account_id: 'a',
  subject: 'Plans',
  from_name: 'Ana',
  from_email: 'ana@example.com',
  date: 'D',
  to: 'me@example.com',
  html_body: '<p>Lunch</p>',
  body: [
    'Lunch is *urgent*, see snake_case_name',
    '# 1 on the list',
    'Menu',
    '---',
    '1. Soup',
    '- Bread',
    'Ask Alex <alex@example.com>',
    '    indented',
    '> Earlier: *maybe*',
  ].join('\n'),
}
const nbsp = '\u00a0'

// The reply's quote: escaped, its older quote still a quote, its indent
// still an indent, and the address showing in the "wrote:" line.
const reply = context.composeValuesFromSource(message, 'reply')
assert.equal(reply.compose_format, 'markdown')
assert.equal(reply.body, '\n\nOn D, Ana \\<ana@example.com> wrote:\n' + [
  '> Lunch is \\*urgent\\*, see snake_case_name',
  '> \\# 1 on the list',
  '> Menu',
  '> \\---',
  '> 1\\. Soup',
  '> \\- Bread',
  '> Ask Alex \\<alex@example.com>',
  '> ' + nbsp.repeat(4) + 'indented',
  '> > Earlier: \\*maybe\\*',
].join('\n'))

// A forward's headers and text are written the same way.
const forward = context.composeValuesFromSource(message, 'forward')
assert.match(forward.body, /\nFrom: Ana \\<ana@example\.com>\n/)
assert.match(forward.body, /\n\nLunch is \\\*urgent\\\*, see snake_case_name\n\\# 1 on the list\n/)
assert.match(forward.body, /\n> Earlier: \\\*maybe\\\*$/)

// HTML replies keep the plain text quote as it was.
format = 'html'
assert.match(context.composeValuesFromSource(message, 'reply').body, /\n> Lunch is \*urgent\*, see snake_case_name\n> # 1 on the list\n/)

console.log('compose markdown quote ok')
