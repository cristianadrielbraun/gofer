// Block a sender's remote images from the message's menu: the item shows
// while the images show without asking, also in a menu that isn't built yet,
// and blocking loads the message again without them, with its notice back.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const from = source.indexOf('function loadRemoteContent(')
const to = source.indexOf('function getEmailBodyBaseTheme(', from)
assert.ok(from >= 0 && to > from, 'found the remote content functions')
const reportStart = source.indexOf('  if (e.data.type === "remoteContentBlocked")')
const reportEnd = source.indexOf('  if (e.data.type === "emailBodyError")', reportStart)
assert.ok(reportStart >= 0 && reportEnd > reportStart, 'found the reports of the message body')

function banner() {
  const classes = new Set(['hidden'])
  return { classList: { add: name => classes.add(name), remove: name => classes.delete(name) }, get hidden() { return classes.has('hidden') } }
}

const built = { hidden: true }
const waiting = { hidden: true }
const other = { hidden: true }
const banners = [banner(), banner()]
const frame = { dataset: { emailId: '7' } }
let frameSrc = '/email/7/body?theme=light'
const loads = []
const requests = []
const toasts = []
let answer = { ok: true, status: 200 }

const context = vm.createContext({
  URL, JSON, Error,
  console: { warn() {} },
  window: { location: { origin: 'https://example.test' } },
  document: {
    querySelector: selector => selector === '[data-email-body-frame][data-email-id="7"]' ? frame : null,
    querySelectorAll(selector) {
      if (selector === '[data-remote-content-banner="7"]') return banners
      if (selector === '[data-block-remote-sender="7"]') return [built]
      if (selector === '[data-block-remote-sender="8"]') return [other]
      if (selector === '[data-mail-message-scope="7"] template[data-lazy-content]') {
        return [{ content: { querySelectorAll: inner => inner === '[data-block-remote-sender="7"]' ? [waiting] : [] } }]
      }
      return []
    },
  },
  fetch(url, options) {
    requests.push([options.method, url])
    return Promise.resolve(answer)
  },
  emailBodyFrameSrc: () => frameSrc,
  setEmailBodyFrameSrc(target, url, reload) {
    assert.equal(target, frame)
    frameSrc = url
    loads.push([url, reload])
  },
  showGoferToast: toast => toasts.push(toast),
  goferT: key => key,
})
vm.runInContext(source.slice(from, to), context)
vm.runInContext('function report(e, emailId) {\n' + source.slice(reportStart, reportEnd) + '\n}', context)
const report = type => context.report({ data: { type } }, '7')
const settle = () => new Promise(resolve => setImmediate(resolve))

;(async () => {
  report('remoteContentShown')
  assert.equal(built.hidden, false, 'the open menu offers to block the sender')
  assert.equal(waiting.hidden, false, 'a menu built later offers it too')
  assert.equal(other.hidden, true, 'another message keeps its own state')

  context.loadRemoteContent('7')
  assert.equal(frame.dataset.remoteLoaded, 'true')
  assert.match(frameSrc, /remote=true/)

  // A block the server refuses leaves everything as it was.
  answer = { ok: false, status: 500 }
  const before = loads.length
  context.blockRemoteSender('7')
  await settle()
  assert.equal(toasts.length, 1, 'a refused block says so')
  assert.equal(built.hidden, false)
  assert.equal(loads.length, before)

  answer = { ok: true, status: 200 }
  context.blockRemoteSender('7')
  await settle()
  assert.deepEqual(requests.at(-1), ['POST', '/api/remote-content/7/block-sender'])
  assert.equal(built.hidden, true, 'nothing left to block')
  assert.equal(waiting.hidden, true)
  assert.equal(loads.length, before + 1, 'the message loads again')
  assert.doesNotMatch(frameSrc, /remote=/)
  assert.equal(loads.at(-1)[1], true, 'also when its address stays the same')
  assert.equal(frame.dataset.remoteLoaded, undefined)

  report('remoteContentBlocked')
  assert.deepEqual(banners.map(b => b.hidden), [false, false], 'the notice is back')
  context.loadRemoteContent('7')
  assert.deepEqual(banners.map(b => b.hidden), [true, true], 'and goes again when the images load')
  assert.equal(toasts.length, 1)
  console.log('ok')
})().catch(error => {
  console.error(error)
  process.exit(1)
})
