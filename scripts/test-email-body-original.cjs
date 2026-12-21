// A message shown as sent ("Original") sits on a white page, like in a
// browser, so a message without its own background stays readable in dark
// Gofer themes. Dark and Light still use the theme's message colors.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => source.slice(source.indexOf(start), source.indexOf(end))

const code = slice('var emailBodyTextOnly =', 'function setupPageRequestOwnership(') +
  slice('function showOriginal(emailId)', 'function setTranslationLoading(emailId)') +
  slice('function translatedEmailBodyURL(', 'function setEmailBodyFrameSrc(') +
  slice('function setEmailBodyModeById(', 'function updateEmailBodySchemeButton(')

function frame(mode, id = '7') {
  return {
    dataset: {emailId: id, bodyMode: mode},
    style: {backgroundColor: '#2a2520'},
    classList: {add() {}},
  }
}

const loaded = []
const attachmentModes = []
const storage = new Map()
let frames = []
const globals = {
  URLSearchParams,
  window: {
    localStorage: {
      getItem: key => storage.get(key),
      setItem: (key, value) => storage.set(key, value),
      removeItem: key => storage.delete(key),
    },
  },
  document: {
    querySelector(selector) {
      if (selector === '[data-mail-attachments="7"]') {
        return {toggleAttribute: (attribute, value) => attachmentModes.push([attribute, value])}
      }
      return frames.find(frame => selector === '[data-email-body-frame][data-email-id="' + frame.dataset.emailId + '"]')
    },
    querySelectorAll: () => frames,
  },
  clearEmailBodyError() {},
  getEmailBodyBaseTheme: () => 'dark',
  oppositeEmailBodyTheme: theme => theme === 'dark' ? 'light' : 'dark',
  defaultEmailBodyMode: () => 'dark',
  readEmailBodyPalette: theme => theme === 'dark' ? {bg: '#2a2520', fg: '#d8ccb4', link: '#d49040'} : {bg: '#f8f2e6', fg: '#2c2418', link: '#1a0dab'},
  emailBodyWantsLargeText: () => false,
  frameForEmail: id => frames.find(frame => frame.dataset.emailId === id),
  setButtonState() {},
  setEmailBodyFrameSrc: (iframe, url) => loaded.push(url),
  updateEmailBodySchemeButton() {},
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

original.dataset.remoteLoaded = 'true'
frames = [original, light]
context.setEmailBodyTextOnly(true)
context.applyEmailBodyTheme()
assert.equal(loaded.length, 2, 'TXT updates every visible body')
for (const [index, id] of ['7', '8'].entries()) {
  const textURL = new URL(loaded[index], 'https://example.test')
  assert.equal(textURL.pathname, '/email/' + id + '/body', 'TXT uses the standard body endpoint')
  assert.equal(textURL.searchParams.get('mode'), 'text')
  assert.equal(textURL.searchParams.has('remote'), false, 'TXT keeps remote content off')
}
loaded.length = 0
assert.deepEqual(attachmentModes.pop(), ['data-email-text-only', true], 'TXT shows its CID attachments')
assert.equal(original.dataset.bodyMode, 'original', 'TXT preserves the rich style for later')

original.dataset.translationActive = 'true'
original.dataset.translationTargetLanguage = 'es'
context.applyEmailBodyTheme(original)
const translatedTextURL = new URL(loaded.pop(), 'https://example.test')
assert.equal(translatedTextURL.pathname, '/email/7/body/translated', 'TXT can show the translation')
assert.equal(translatedTextURL.searchParams.get('mode'), 'text')
assert.equal(translatedTextURL.searchParams.get('target_language'), 'es')
assert.equal(translatedTextURL.searchParams.has('remote'), false, 'translated TXT keeps remote content off')

context.showOriginal('7')
assert.match(loaded.pop(), /^\/email\/7\/body\?.*mode=text/, 'showing the original language keeps TXT enabled')
assert.equal(original.dataset.translationActive, undefined)

const reloaded = vm.createContext({...globals})
vm.runInContext(code, reloaded)
const lazy = frame(undefined, '9')
reloaded.applyEmailBodyTheme(lazy)
assert.match(loaded.pop(), /^\/email\/9\/body\?.*mode=text/, 'a freshly opened body uses saved TXT on its first request')

original.dataset.translationActive = 'true'
context.setEmailBodyModeById('7', 'light')
const translatedRichURL = new URL(loaded.shift(), 'https://example.test')
assert.equal(translatedRichURL.pathname, '/email/7/body/translated', 'a rich style exits TXT and keeps translation active')
assert.equal(translatedRichURL.searchParams.has('mode'), false)
assert.equal(translatedRichURL.searchParams.get('remote'), 'true', 'rich mode restores the remote content preference')
assert.doesNotMatch(loaded.shift(), /mode=text/, 'exiting TXT restores other visible bodies')
assert.deepEqual(attachmentModes.pop(), ['data-email-text-only', false], 'rich mode hides CID attachments')
assert.equal(storage.size, 0, 'leaving TXT clears its saved preference')

console.log('Email body original tests passed')
