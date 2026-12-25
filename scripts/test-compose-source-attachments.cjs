// A reply or forward tells the server which message it quotes, the only one
// whose attachments it may send again, and the quoted HTML loses any compose
// attributes its sender wrote into it, which could name another attachment.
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

// A template that knows only <img> tags and their attributes, enough for the
// functions under test.
function fakeTemplate() {
  let parts = []
  const parse = html => {
    parts = []
    let rest = html
    const tag = /<img\b([^>]*)>/i
    for (let m = rest.match(tag); m; m = rest.match(tag)) {
      parts.push(rest.slice(0, m.index))
      const attrs = new Map()
      for (const a of m[1].matchAll(/([\w-]+)="([^"]*)"/g)) attrs.set(a[1], a[2])
      parts.push({
        attrs,
        removeAttribute: name => attrs.delete(name),
        getAttribute: name => attrs.has(name) ? attrs.get(name) : null,
        setAttribute: (name, value) => attrs.set(name, String(value)),
      })
      rest = rest.slice(m.index + m[0].length)
    }
    parts.push(rest)
  }
  const template = {
    content: { querySelectorAll: selector => (assert.equal(selector, 'img'), parts.filter(p => typeof p !== 'string')) },
  }
  Object.defineProperty(template, 'innerHTML', {
    set: parse,
    get: () => parts.map(p => typeof p === 'string' ? p : '<img' + [...p.attrs].map(([k, v]) => ` ${k}="${v}"`).join('') + '>').join(''),
  })
  return template
}

const context = vm.createContext({
  document: { createElement: name => (assert.equal(name, 'template'), fakeTemplate()) },
  composeAddress: (name, email) => name ? name + ' <' + email + '>' : email,
  composeAccountEmail: () => 'alex@example.com',
  composeDefaultFormat: () => 'html',
  composeDedupeAddresses: parts => parts.filter(Boolean).join(', '),
  composeNormalizeMessageID: id => id,
  composeSourceBodyHTML: msg => msg.html_body,
  _composePlainToHTML: text => text,
  _escapeComposeHTML: text => String(text),
})
loadI18n(context, 'en')
vm.runInContext([
  slice('function _composeDropImageRefs(', 'function composeSourceBodyHTML('),
  slice('function composeQuoteAttribution(', 'function composeSourceRemoteAllowed('),
  slice('function composeReplyHTML(', 'function focusComposePrefill('),
  source.slice(source.indexOf('function composeRecipientAddress('), source.indexOf('\n}\n', source.indexOf('function composeRecipientAddress(')) + 3),
].join('\n'), context)

const message = {
  email_id: '42', account_id: 'a', subject: 'Lunch on Friday?', from_name: 'Sam', from_email: 'sam@example.org',
  date: 'D', to: 'alex@example.com', body: 'Pizza?', html_body: '<p>Pizza?</p>',
}
for (const mode of ['reply', 'reply-all', 'forward']) {
  assert.equal(context.composeValuesFromSource(message, mode).source_email_id, '42', mode)
}

const quoted = context._composeDropImageRefs(
  '<p>Menu</p><img src="cid:pixel@example.org" alt="menu" width="1" data-remote-src="https://example.org/a.png" ' +
  'data-compose-inline-image="" data-existing-attachment-id="1" data-attachment-id="1" data-content-id="pixel@example.org" ' +
  'data-filename="chart.png" data-content-type="image/png" data-size="9" data-preview-url="/a" data-compose-inline-quoted="" data-compose-remote-src="https://example.org/b.png">')
assert.equal(quoted, '<p>Menu</p><img src="cid:pixel@example.org" alt="menu" width="1" data-remote-src="https://example.org/a.png">')

console.log('compose source attachments: ok')
