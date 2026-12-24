// The Translate button follows the interface's language until the person chooses another.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('    function targetLanguage() {')
const code = source.slice(start, source.indexOf('    function normalizeTranslationLanguageCode(', start))

function target(locale, chosen) {
  const context = vm.createContext({
    window: {goferLocale: locale},
    setting: (key, fallback) => key === 'translation_target_language' && chosen ? chosen : fallback,
  })
  vm.runInContext(code + '\nresult = {target: targetLanguage(), offered: translationLanguages.map(l => l.code)}', context)
  assert.ok(context.result.offered.includes(context.result.target.toLowerCase()), `${context.result.target} has a name`)
  return context.result.target
}

for (const [locale, want] of [['it', 'it'], ['ro', 'ro'], ['pt-br', 'pt'], ['zh-cn', 'zh-CN'], ['en', 'en'], [undefined, 'en']]) {
  assert.equal(target(locale, 'auto'), want, `automatic, interface in ${locale}`)
  assert.equal(target(locale, ''), want, `never chosen, interface in ${locale}`)
}
assert.equal(target('it', 'de'), 'de', 'a chosen language stays')
assert.equal(target('it', 'en'), 'en', 'English chosen on purpose stays')

console.log('Email translation language tests passed')
