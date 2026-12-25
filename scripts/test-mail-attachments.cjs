// A message opened for the first time gets its attachments with its body. The
// list of them waits outside the body's frame, so it hears the frame's report
// only when the report bubbles.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const view = fs.readFileSync(path.join(__dirname, '../internal/views/mailview.templ'), 'utf8')

const from = source.lastIndexOf('window.addEventListener("message"', source.indexOf('type === "emailBodyReady"'))
const to = source.indexOf('\n})\n', from)
assert.ok(from >= 0 && to > from, 'found the listener for the body frame')

const heard = []
const frame = {
  dataset: {}, style: {}, classList: {add() {}, remove() {}}, clientWidth: 600,
  getAttribute: name => (name === 'data-email-id' ? '7' : null),
  dispatchEvent: event => heard.push([event.type, event.bubbles]),
}
let listener = null
vm.runInNewContext(source.slice(from, to + 4), {
  window: {addEventListener: (type, callback) => { listener = callback }},
  document: {querySelector: () => null, querySelectorAll: () => []},
  emailBodyFrameFor: () => frame,
  clearEmailBodyError() {},
  showEmailBodyError() {},
  // Mailvelope isn't part of this test; a body only tells it it arrived.
  showEmailInMailvelope() {},
  CustomEvent: class { constructor(type, options = {}) { this.type = type; this.bubbles = options.bubbles === true } },
})

const trigger = view.match(/hx-trigger="(\S+) from:closest \.mail-view-content once"/)
assert.ok(trigger, 'the list waits for an event from the message it is in')
listener({source: {}, data: {type: 'emailBodyError', emailId: '7', message: 'No answer'}})
assert.deepEqual(heard, [], 'a body that could not be downloaded brings no attachments')
frame._bodyReported = false
listener({source: {}, data: {type: 'emailBodyResize', emailId: '7', height: 120, width: 600}})
assert.deepEqual(heard, [], 'geometry alone does not tell the attachment list the body arrived')
listener({source: {}, data: {type: 'emailBodyReady', emailId: '7'}})
assert.deepEqual(heard, [[trigger[1], true]], 'a body that arrived tells the list around it')
console.log('mail attachments: ok')
