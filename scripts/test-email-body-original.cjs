// A message shown as sent ("Original") sits on a white page, like in a
// browser, so a message without its own background stays readable in dark
// Gofer themes. Dark and Light still use the theme's message colors.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => source.slice(source.indexOf(start), source.indexOf(end))

const code = slice('var emailBodyMarkdown =', 'function setupPageRequestOwnership(') +
  slice('function showOriginal(emailId)', 'function setTranslationLoading(emailId)') +
  slice('function translatedEmailBodyURL(', 'function setEmailBodyFrameSrc(') +
  slice('function setEmailBodyModeById(', 'function advanceEmailBodyMode(')

function frame(mode, id = '7') {
  return {
    dataset: {emailId: id, bodyMode: mode},
    style: {backgroundColor: '#2a2520'},
    classList: {add() {}},
  }
}

const loaded = []
const selectedStyles = new Map()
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
    querySelector: selector => frames.find(frame => selector === '[data-email-body-frame][data-email-id="' + frame.dataset.emailId + '"]'),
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
  updateEmailBodySchemeButton: (iframe, baseTheme, theme, mode) => selectedStyles.set(iframe.dataset.emailId, mode),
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

const light = frame('light', '8')
context.applyEmailBodyTheme(light)
assert.equal(light.style.backgroundColor, '#f8f2e6', 'Light uses the theme color')

loaded.length = 0
frames = [original, light]
original.dataset.remoteLoaded = 'true'
context.setEmailBodyMarkdown(true)
context.applyEmailBodyTheme()
assert.equal(loaded.length, 2, 'MD updates the visible message bodies')
const markdownURL = new URL(loaded.shift(), 'https://example.test')
assert.equal(markdownURL.pathname, '/email/7/body')
assert.equal(markdownURL.searchParams.get('mode'), 'markdown')
assert.equal(markdownURL.searchParams.get('remote'), 'true')
assert.equal(original.style.backgroundColor, '#2a2520', 'MD from Original uses the reader palette')
assert.equal(selectedStyles.get('7'), 'dark', 'MD reflects the active palette in the style controls')
assert.match(loaded.shift(), /^\/email\/8\/body\?.*mode=markdown/)

const reloaded = vm.createContext({...globals})
vm.runInContext(code, reloaded)
reloaded.applyEmailBodyTheme(frame(undefined, '9'))
assert.match(loaded.pop(), /^\/email\/9\/body\?.*mode=markdown/, 'Saved MD applies to the first frame URL')

original.dataset.translationActive = 'true'
original.dataset.translationTargetLanguage = 'es'
context.applyEmailBodyTheme(original)
const translatedURL = new URL(loaded.pop(), 'https://example.test')
assert.equal(translatedURL.pathname, '/email/7/body/translated')
assert.equal(translatedURL.searchParams.get('mode'), 'markdown')
assert.equal(translatedURL.searchParams.get('target_language'), 'es')
assert.equal(translatedURL.searchParams.get('remote'), 'true')

context.showOriginal('7')
assert.match(loaded.pop(), /^\/email\/7\/body\?.*mode=markdown/, 'Returning to the original language keeps MD active')

context.setEmailBodyMarkdown(false)
context.applyEmailBodyTheme()
assert.match(loaded.shift(), /mode=original/, 'Turning MD off restores the previous style')
assert.equal(selectedStyles.get('7'), 'original')
assert.doesNotMatch(loaded.shift(), /mode=markdown/)
assert.equal(storage.size, 0)

context.setEmailBodyMarkdown(true)
context.setEmailBodyModeById('8', 'original')
assert.equal(loaded.length, 2, 'Selecting Original exits MD for all visible bodies')
assert.match(loaded.shift(), /mode=original/)
assert.match(loaded.shift(), /mode=original/)
assert.equal(storage.size, 0)

console.log('Email body mode tests passed')
