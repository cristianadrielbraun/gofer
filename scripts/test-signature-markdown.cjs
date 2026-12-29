// The signature editor's Markdown tab: the signature's own images show as
// short references, ![logo](image-1), and go back in, with their size, for
// the Markdown that is saved. In compose, plain text takes a Markdown
// signature's text from its HTML, without the marks.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const read = file => fs.readFileSync(path.join(__dirname, '../assets/js', file), 'utf8')
const app = read('app.js')
const settings = read('settings.js')
const slice = (source, start, end) => {
  const from = source.indexOf(start)
  assert.ok(from >= 0, `${start} is missing`)
  const to = source.indexOf(end, from)
  assert.ok(to > from, `${end} is missing`)
  return source.slice(from, to)
}

const entities = { '&amp;': '&', '&quot;': '"', '&#39;': "'", '&lt;': '<', '&gt;': '>' }
const context = vm.createContext({
  document: {
    // A textarea decodes the entities in an attribute's value.
    createElement: () => ({ set innerHTML(html) { this.value = html.replace(/&(amp|quot|#39|lt|gt);/g, m => entities[m]) } }),
  },
  _composeHTMLText: html => html.replace(/<[^>]*>/g, ''),
  _composeHTMLMarkdown: html => 'converted ' + html,
  _sanitizeComposeHTML: html => html,
  _composeSignatureLinkCodes: html => html,
  _composeSignatureMacros: html => html,
})
vm.runInContext([
  slice(app, 'function _escapeComposeHTML(', 'function _sanitizeComposeImageStyle('),
  slice(app, 'function _composeMarkdownText(', 'var _COMPOSE_MARKDOWN_BLOCK'),
  slice(app, 'function composeSignatureHTML(', 'function existingComposeSignature('),
  slice(settings, '// The Markdown tab writes the signature as text', 'function signatureMarkdownFromHTML('),
].join('\n'), context)

const logo = 'data:image/png;base64,iVBORw0KGgo='
const badge = 'data:image/png;base64,R0lGODlh'
const full = [
  '**Alex Morgan**',
  `![Logo](${logo})`,
  `<img src="${badge}" alt="Team &amp; badge" width="120" height="40">`,
  `![Logo again](${logo})`,
  '![Web](https://example.com/web.png)',
].join('\n')

// The editor shows each image of the signature as a short reference, the
// same image the same one; a web image stays as written.
const form = {}
const short = context.signatureMarkdownShort(form, full)
assert.equal(short, [
  '**Alex Morgan**',
  '![Logo](image-1)',
  '![Team & badge](image-2)',
  '![Logo again](image-1)',
  '![Web](https://example.com/web.png)',
].join('\n'))
assert.deepEqual({ ...form._signatureImages['image-2'] }, { src: badge, width: '120', height: '40' })

// What is saved has the images back, a sized one as an <img> with its size.
assert.equal(context.signatureMarkdownFull(form, short), [
  '**Alex Morgan**',
  `![Logo](${logo})`,
  `<img src="${badge}" alt="Team &amp; badge" width="120" height="40">`,
  `![Logo again](${logo})`,
  '![Web](https://example.com/web.png)',
].join('\n'))
// A reference the signature has no image for stays as typed.
assert.equal(context.signatureMarkdownFull(form, '![Gone](image-9)'), '![Gone](image-9)')
// A line moved or typed again keeps its image.
assert.equal(context.signatureMarkdownFull(form, '![Badge](image-2)\n**Alex**'), `<img src="${badge}" alt="Badge" width="120" height="40">\n**Alex**`)

// Compose: plain text shows a Markdown signature's text, not its marks; a
// signature written in HTML keeps its own text, as before.
const plainHTML = sig => context.composeSignatureHTML({ id: 's1', ...sig }, 'auto', 'plain')
assert.match(plainHTML({ format: 'markdown', text_body: '**Alex Morgan**', html_body: '<p><strong>Alex Morgan</strong></p>' }), />Alex Morgan<\/div>$/)
assert.match(plainHTML({ text_body: 'Alex, by hand', html_body: '<p>Alex</p>' }), />Alex, by hand<\/div>$/)

console.log('signature markdown ok')
