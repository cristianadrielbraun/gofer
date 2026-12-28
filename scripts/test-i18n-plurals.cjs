// goferTn picks a counted message's form by the language's plural rules.
const assert = require('node:assert')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/i18n.js'), 'utf8')

function load(locale, messages) {
  const window = { GOFER_I18N: { locale, messages } }
  vm.runInContext(source, vm.createContext({ window, document: { currentScript: { dataset: {} } }, Intl, Date }))
  return window
}

const russian = load('ru', {
  'msg.one': '{count} письмо', 'msg.few': '{count} письма', 'msg.many': '{count} писем', 'msg.other': '{count} письма',
  'new.one': '{count} file', 'new.other': '{count} files',
})
assert.strictEqual(russian.goferTn('msg', 1), '1 письмо')
assert.strictEqual(russian.goferTn('msg', 21), '21 письмо')
assert.strictEqual(russian.goferTn('msg', 3), '3 письма')
assert.strictEqual(russian.goferTn('msg', 5), '5 писем')
assert.strictEqual(russian.goferTn('new', 5), '5 files')

// The languages Gofer already had keep their text: ".one" for 1 and ".other"
// for every other count.
const counts = [1000000]
for (let count = 0; count <= 200; count++) counts.push(count)
for (const locale of ['de', 'en', 'es', 'it', 'pt-br', 'ro', 'zh-cn']) {
  const context = loadI18n({}, locale)
  for (const count of counts) {
    const values = { count: new Intl.NumberFormat(locale).format(count) }
    const form = count === 1 ? '.one' : '.other'
    assert.strictEqual(context.goferTn('js.mail.count.messages', count), context.goferT('js.mail.count.messages' + form, values), locale + ' ' + count)
  }
}

console.log('plural forms: ok')
