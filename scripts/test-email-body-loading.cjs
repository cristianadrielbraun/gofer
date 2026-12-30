const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const from = source.indexOf('function emailBodyFrameFor(')
const to = source.indexOf('function allowRemoteContent(', from)
const translationStart = source.indexOf('    function translateEmail(')
const translationEnd = source.indexOf('    window.goferEmailTranslationFrameLoaded', translationStart)
assert.ok(from >= 0 && to > from, 'found the body frame lifecycle')
assert.ok(translationStart >= 0 && translationEnd > translationStart, 'found the translation action')

function element(...classes) {
  const classNames = new Set(classes)
  return {
    childNodes: [],
    style: {},
    classList: {
      add: name => classNames.add(name),
      remove: name => classNames.delete(name),
      contains: name => classNames.has(name),
    },
    appendChild(child) { this.childNodes.push(child) },
    setAttribute() {},
    addEventListener(type, callback) { this[type] = callback },
  }
}

const navigations = []
const printedFrames = []
const loader = element()
let loaderAttached = true
loader.remove = () => { loaderAttached = false }
let errorCard = null
let src = ''
const frame = {
  ...element('opacity-0'),
  dataset: {emailId: '7'},
  style: {},
  isConnected: true,
  clientWidth: 375,
  contentWindow: {location: {replace: url => navigations.push(url)}},
  matches: selector => selector === '[data-email-body-frame]',
  getAttribute: name => name === 'src' ? src || null : '7',
  set src(url) { src = url; navigations.push(url) },
  dispatchEvent() {},
  parentNode: {
    insertBefore(card, sibling) {
      assert.equal(sibling, frame)
      errorCard = card
      card.remove = () => { errorCard = null }
    },
  },
}

const events = {}
const listen = (type, callback) => { events[type] = callback }
const timers = new Map()
let nextTimer = 0
let narrow = true
const context = vm.createContext({
  URL, URLSearchParams,
  window: {addEventListener: listen, location: {origin: 'https://example.test'}, matchMedia: () => ({matches: narrow})},
  document: {
    addEventListener: listen,
    getElementById: () => null,
    querySelectorAll: selector => selector === '[data-email-body-frame]' && frame.isConnected ? [frame] : [],
    querySelector(selector) {
      if (selector === '[data-email-body-frame][data-email-id="7"]') return frame
      if (selector === '[data-email-body-loading="7"]') return loaderAttached ? loader : null
      if (selector === '[data-email-body-error="7"]') return errorCard
      return null
    },
    createElement: () => element(),
    body: {appendChild(child) { printedFrames.push(child) }},
  },
  CustomEvent: class {},
  getEmailBodyBaseTheme: () => 'light',
  defaultEmailBodyMode: () => 'light',
  readEmailBodyPalette: () => ({}),
  updateEmailBodySchemeButton() {},
  goferT: key => key,
  setTimeout(callback, delay) {
    timers.set(++nextTimer, {callback, delay})
    return nextTimer
  },
  clearTimeout: timer => timers.delete(timer),
})
vm.runInContext(source.slice(from, to), context)

function report(data, source = frame.contentWindow) {
  const requestId = new URL(navigations.at(-1)).searchParams.get('body_request')
  events.message({source, data: {emailId: '7', requestId, ...data}})
}
function measure(height, width) {
  report({type: 'emailBodyResize', height, width})
}
function bodyReady() {
  report({type: 'emailBodyReady'})
}
function timer(delay) {
  assert.equal(timers.size, 1, 'one watchdog for the current request')
  const [[id, active]] = timers
  assert.equal(active.delay, delay)
  return active.callback.bind(null)
}
function loading() {
  return loaderAttached && !loader.classList.contains('hidden')
}

context.applyEmailBodyTheme(frame)
assert.match(navigations[0], /\/email\/7\/body\?theme=light&text=large&body_request=\d+$/)
assert.equal(loading(), true, 'the loader stays visible while the first request is pending')
const firstWatchdog = timer(15000)
report({type: 'emailBodyResize', height: 150, width: 375}, {})
for (const [height, width] of [[0, 375], [150, 0], [-1, 375], [150, Infinity], [NaN, 375], [25000, 375]]) measure(height, width)
assert.equal(loading(), true, 'geometry alone never settles the request')
assert.equal(frame.classList.contains('opacity-0'), false, 'the frame is visible before any measurement')
assert.equal(frame.style.height, undefined, 'large reports never change the narrow reading viewport')
context.applyEmailBodyTheme(frame)
assert.equal(navigations.length, 1, 'the same pending body starts no second request')
assert.equal(timers.size, 1)
firstWatchdog()
timers.clear()
assert.equal(loading(), false, 'a stalled request exposes the retry action before load')
assert.equal(errorCard.childNodes[1].textContent, 'js.common.please_try_again')
assert.equal(navigations.length, 1, 'the watchdog does not fetch')
assert.equal(frame.hidden, false, 'a timeout never hides the reading viewport')
bodyReady()
assert.equal(frame.hidden, false, 'late readiness leaves the frame visible')
assert.equal(loading(), false, 'a late body recovers the timed-out reader without any dimensions')
assert.equal(errorCard, null)
assert.equal(loaderAttached, true, 'the loader is retained for the next navigation')
assert.equal(frame.classList.contains('opacity-0'), false)
context.applyEmailBodyTheme(frame)
assert.equal(navigations.length, 1, 'an incidental update does not reload the same visible body')

frame.dataset.bodyMode = 'original'
context.applyEmailBodyTheme(frame)
assert.match(navigations[1], /mode=original/)
assert.equal(loading(), true, 'a later mode change shows the loader again')
assert.equal(frame.hidden, false)
const staleWatchdog = timer(15000)
const previousRequest = new URL(navigations[1]).searchParams.get('body_request')
frame.dataset.bodyMode = 'dark'
context.applyEmailBodyTheme(frame)
assert.match(navigations[2], /theme=dark/)
staleWatchdog()
assert.equal(loading(), true, 'a superseded watchdog cannot settle a newer navigation')
assert.equal(errorCard, null)
report({type: 'emailBodyResize', height: 325, width: 375, requestId: previousRequest})
report({type: 'emailBodyReady', requestId: previousRequest})
report({type: 'emailBodyError', kind: 'unavailable', message: 'Previous document error', requestId: previousRequest})
assert.equal(loading(), true, 'an old document in the same WindowProxy cannot settle this request')
assert.equal(errorCard, null)
assert.equal(src, navigations[0], 'later requests use location replacement')
context.applyEmailBodyTheme(frame)
assert.equal(navigations.length, 3, 'the same pending URL does not restart the navigation')

// A deliberate server error survives stale measurements and load notifications.
report({type: 'emailBodyError', kind: 'unavailable', message: 'The test server is unavailable.'})
bodyReady()
events.load({target: frame})
assert.equal(loading(), false)
assert.equal(errorCard.childNodes[1].textContent, 'The test server is unavailable.')
assert.equal(frame.hidden, true)
assert.equal(timers.size, 0)
errorCard.childNodes[2].childNodes[0].click()
assert.equal(navigations.length, 4, 'Retry reloads the body after a server error')
const previous = new URL(navigations[2])
const retryURL = new URL(navigations[3])
assert.notEqual(retryURL.searchParams.get('body_request'), previous.searchParams.get('body_request'))
previous.searchParams.delete('body_request')
retryURL.searchParams.delete('body_request')
assert.equal(retryURL.href, previous.href, 'Retry retains all reader options')
assert.equal(loading(), true)
assert.equal(errorCard, null)

const loadingWatchdog = timer(15000)
events.load({target: frame})
const silenceWatchdog = timer(2000)
loadingWatchdog()
assert.equal(loading(), true, 'an old pre-load timer cannot replace the post-load watchdog')
silenceWatchdog()
timers.clear()
assert.equal(errorCard.childNodes[1].textContent, 'js.mail.body.no_response')
assert.equal(frame.hidden, false, 'a loaded document stays visible when its scripts do not reply')
context.applyEmailBodyTheme(frame)
assert.equal(navigations.length, 4, 'an incidental update leaves the stalled request and its error in place')
errorCard.childNodes[2].childNodes[0].click()
assert.equal(navigations.length, 5, 'Retry can also reload a silent frame')
bodyReady()
assert.equal(loading(), false)
assert.equal(errorCard, null)

frame.dataset.bodyMode = 'light'
context.applyEmailBodyTheme(frame)
assert.equal(navigations.length, 6)
context.document.hidden = true
events.visibilitychange()
assert.equal(timers.size, 0, 'hiding the page pauses pending watchdogs')
context.document.hidden = false
events.pageshow()
events.visibilitychange()
assert.equal(navigations.length, 6, 'restoring the page never fetches again')
timer(15000)
const thread = { open: false, matches: () => true, querySelectorAll: () => [frame] }
events.toggle({target: thread})
assert.equal(timers.size, 0, 'a closed thread pauses its watchdog')
thread.open = true
events.toggle({target: thread})
const reopened = timer(15000)
frame.clientWidth = 0
measure(150, 0)
reopened()
timers.clear()
assert.equal(loading(), true, 'collapsed sizes produce neither success nor a timeout card')
assert.equal(errorCard, null)
frame.clientWidth = 375
events.toggle({target: thread})
const detachedWatchdog = timer(15000)
frame.isConnected = false
detachedWatchdog()
timers.clear()
assert.equal(errorCard, null, 'a detached frame cannot change the active view')
frame.isConnected = true
measure(0, 0)
bodyReady()
assert.equal(loading(), false, 'ready ends loading even when the body reports no usable dimensions')
assert.equal(frame.hidden, false)
narrow = false
context.applyEmailBodyTheme(frame)
assert.equal(frame.dataset.bodyScrollViewport, 'false', 'desktop requests use content fit')
bodyReady()
measure(420, 700)
assert.equal(frame.style.height, '420px', 'desktop still fits ordinary messages to their content')
measure(0, 0)
assert.equal(frame.style.height, '420px', 'invalid geometry leaves desktop fit intact')
narrow = true
const requestsBeforeResize = navigations.length
measure(710, 375)
assert.equal(frame.style.height, '710px', 'narrowing a desktop document keeps its body fully visible')
assert.equal(navigations.length, requestsBeforeResize, 'a resize does not fetch')

const translateButton = element()
Object.assign(context, {
  frameForEmail: () => frame,
  provider: () => 'google_web_basic',
  setTranslationLoading() { translateButton.disabled = true },
})
context.window.goferEmailTranslationFrameLoaded = () => {
  translateButton.disabled = false
  translateButton.classList.remove('opacity-60')
}
vm.runInContext(source.slice(translationStart, translationEnd), context)
context.translateEmail('7', translateButton, 'es')
assert.equal(navigations.length, requestsBeforeResize + 1)
assert.equal(translateButton.disabled, true, 'a new translation starts loading')
bodyReady()
context.translateEmail('7', translateButton, 'es')
assert.equal(navigations.length, requestsBeforeResize + 1, 'reselecting the loaded language makes no request')
assert.equal(translateButton.disabled, false, 'Show original remains available')
assert.equal(translateButton.classList.contains('opacity-60'), false)

context.loadRemoteContent('7')
assert.equal(navigations.length, requestsBeforeResize + 2)
assert.equal(new URL(navigations.at(-1)).searchParams.get('remote'), 'true')
context.applyEmailBodyTheme(frame)
assert.equal(navigations.length, requestsBeforeResize + 2, 'applying unchanged options after allowing images reuses the request')
bodyReady()
context.translateEmail('7', translateButton, 'fr')
assert.equal(navigations.length, requestsBeforeResize + 3, 'a different language starts a new request')
assert.equal(translateButton.disabled, true)

const previousNavigationCount = navigations.length
frame.dataset.bodyMode = 'text'
frame.dataset.translationActive = 'true'
frame.dataset.translationProvider = 'deepl'
frame.dataset.translationTargetLanguage = 'tr'
frame.dataset.remoteLoaded = 'true'
assert.equal(context.applyEmailBodyTheme(frame), true)
assert.equal(navigations.length, previousNavigationCount + 1, 'translated TXT requests a new body')
const translatedText = new URL(navigations.at(-1))
assert.equal(translatedText.pathname, '/email/7/body/translated')
assert.equal(translatedText.searchParams.get('mode'), 'text')
assert.equal(translatedText.searchParams.get('text'), 'large')
assert.equal(translatedText.searchParams.get('provider'), 'deepl')
assert.equal(translatedText.searchParams.get('target_language'), 'tr')
assert.equal(translatedText.searchParams.has('remote'), false, 'TXT suppresses remote images')
assert.equal(context.applyEmailBodyTheme(frame), false, 'a pending translated TXT URL is reused')
assert.equal(loading(), true)
bodyReady()
assert.equal(loading(), false)
const withRemote = new URL(translatedText)
withRemote.searchParams.set('remote', 'true')
assert.equal(context.setEmailBodyFrameSrc(frame, withRemote), false)
assert.equal(navigations.length, previousNavigationCount + 1, 'TXT prevents a remote-image reload even when requested')

const printStart = source.indexOf('function printEmail(emailId)')
const printEnd = source.indexOf('// The source dialog', printStart)
assert.ok(printStart >= 0 && printEnd > printStart, 'found the print action')
vm.runInContext(source.slice(printStart, printEnd), context)
context.printEmail('7')
const printURL = new URL(printedFrames.at(-1).src, 'https://example.test')
assert.equal(printURL.searchParams.get('mode'), 'text', 'printing preserves the active TXT style')
assert.equal(printURL.searchParams.has('remote'), false, 'printing TXT does not request remote content')

console.log('Email body loading tests passed')
