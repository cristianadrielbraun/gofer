// A message shown as sent ("Original") sits on a white page, like in a
// browser, so a message without its own background stays readable in dark
// Gofer themes. Dark and Light still use the theme's message colors.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => source.slice(source.indexOf(start), source.indexOf(end))

const code = slice('function applyEmailBodyTheme(', 'var emailBodyRequestID') +
  slice('function showOriginal(emailId)', 'function setTranslationLoading(emailId)') +
  slice('function translatedEmailBodyURL(', 'function setEmailBodyFrameSrc(') +
  slice('function defaultEmailBodyMode()', 'var emailBodyPaletteCache') +
  slice('function setEmailBodyMode(', 'function updateEmailBodySchemeButton(') +
  slice('function updateEmailBodySchemeButton(', 'function updateEmailBodyModeToggle(')

function frame(mode, id = '7') {
  const attributes = new Map()
  return {
    dataset: {emailId: id, bodyMode: mode},
    style: {backgroundColor: '#2a2520'},
    classList: {add() {}},
    isConnected: true,
    parentElement: {toggleAttribute: (name, value) => attributes.set(name, value)},
    attributes,
  }
}

const loaded = []
let frames = []
const settings = {email_body_style: 'theme'}
const goferSettings = {get: key => settings[key]}
const globals = {
  URLSearchParams,
  GoferSettings: goferSettings,
  window: {
    GoferSettings: goferSettings,
  },
  document: {
    documentElement: {getAttribute: () => 'classic'},
    querySelector(selector) {
      return frames.find(frame => selector === '[data-email-body-frame][data-email-id="' + frame.dataset.emailId + '"]')
    },
    querySelectorAll: () => [],
  },
  clearEmailBodyError() {},
  getEmailBodyBaseTheme: () => 'dark',
  frameForEmail: id => frames.find(frame => frame.dataset.emailId === id),
  setButtonState() {},
  readEmailBodyPalette: theme => theme === 'dark' ? {bg: '#2a2520', fg: '#d8ccb4', link: '#d49040'} : {bg: '#f8f2e6', fg: '#2c2418', link: '#1a0dab'},
  emailBodyWantsLargeText: () => false,
  setEmailBodyFrameSrc: (iframe, url) => { loaded.push(url); return true },
  updateEmailBodyModeToggle() {},
  goferT: key => key,
}
const context = vm.createContext({...globals})
vm.runInContext(code, context)

const original = frame('original')
context.applyEmailBodyTheme(original)
assert.equal(original.style.backgroundColor, '#ffffff', 'Original sits on a white page in a dark theme')
assert.match(loaded.pop(), /mode=original/)

const dark = frame('dark')
context.applyEmailBodyTheme(dark)
assert.equal(dark.style.backgroundColor, '#2a2520', 'Dark uses the theme color')
loaded.pop()

const light = frame('light', '8')
context.applyEmailBodyTheme(light)
assert.equal(light.style.backgroundColor, '#f8f2e6', 'Light uses the theme color')
loaded.pop()

const text = frame('text')
text.dataset.remoteLoaded = 'true'
frames = [text, light]
context.applyEmailBodyTheme(text)
const textURL = new URL(loaded.pop(), 'https://example.test')
assert.equal(textURL.pathname, '/email/7/body', 'TXT uses the standard body endpoint')
assert.equal(textURL.searchParams.get('mode'), 'text')
assert.equal(textURL.searchParams.has('remote'), false, 'TXT keeps remote content off')
assert.equal(text.attributes.get('data-email-text-only'), true, 'TXT applies only to this message body')
assert.equal(light.attributes.get('data-email-text-only'), false, 'TXT leaves other messages unchanged')

text.dataset.translationActive = 'true'
text.dataset.translationTargetLanguage = 'es'
context.applyEmailBodyTheme(text)
const translatedTextURL = new URL(loaded.pop(), 'https://example.test')
assert.equal(translatedTextURL.pathname, '/email/7/body/translated', 'TXT can show the translation')
assert.equal(translatedTextURL.searchParams.get('mode'), 'text')
assert.equal(translatedTextURL.searchParams.get('target_language'), 'es')
assert.equal(translatedTextURL.searchParams.has('remote'), false, 'translated TXT keeps remote content off')

context.showOriginal('7')
assert.match(loaded.pop(), /^\/email\/7\/body\?.*mode=text/, 'showing the original language keeps TXT enabled')
assert.equal(text.dataset.translationActive, undefined)

const reloaded = vm.createContext({...globals})
vm.runInContext(code, reloaded)
const lazy = frame(undefined, '9')
settings.email_body_style = 'text'
reloaded.applyEmailBodyTheme(lazy)
assert.match(loaded.pop(), /^\/email\/9\/body\?.*mode=text/, 'a freshly opened body uses saved TXT on its first request')
settings.email_body_style = 'theme'

text.dataset.translationActive = 'true'
context.setEmailBodyModeById('7', 'light')
const translatedRichURL = new URL(loaded.shift(), 'https://example.test')
assert.equal(translatedRichURL.pathname, '/email/7/body/translated', 'a rich style exits TXT and keeps translation active')
assert.equal(translatedRichURL.searchParams.has('mode'), false)
assert.equal(translatedRichURL.searchParams.get('remote'), 'true', 'rich mode restores the remote content preference')
assert.equal(text.attributes.get('data-email-text-only'), false, 'a rich style clears the per-message TXT marker')
assert.equal(light.dataset.bodyMode, 'light', 'changing one message leaves the other message style unchanged')

const cycle = frame('dark')
for (const expected of ['light', 'original', 'text', 'dark']) {
  context.advanceEmailBodyMode(cycle)
  assert.equal(cycle.dataset.bodyMode, expected, 'the mobile cycle includes TXT as one per-message style')
}
assert.equal(source.includes('gofer:email_body_text_only'), false, 'TXT is not stored as a browser-wide preference')

console.log('Email body original tests passed')
