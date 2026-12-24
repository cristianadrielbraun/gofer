// Dialogs that fill a phone's screen, such as the account wizard: what the
// styles for small screens have to keep readable and within reach.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

const read = file => fs.readFileSync(path.join(__dirname, '..', file), 'utf8')

// The rules a style sheet has for small screens, in order.
function phoneRules(file) {
  const css = read(file).replace(/\/\*[\s\S]*?\*\//g, '')
  const rules = []
  for (const block of css.matchAll(/@media \(max-width: 1023\.98px\) \{/g)) {
    const start = block.index + block[0].length
    let end = start
    for (let depth = 1; depth > 0; end++) {
      assert(end < css.length, `${file} has a block that doesn't end`)
      if (css[end] === '{') depth++
      if (css[end] === '}') depth--
    }
    for (const rule of css.slice(start, end - 1).matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      const values = {}
      for (const line of rule[2].split(';')) {
        const colon = line.indexOf(':')
        if (colon > 0) values[line.slice(0, colon).trim()] = line.slice(colon + 1).trim()
      }
      rules.push({ selectors: rule[1].split(',').map(s => s.trim().replace(/\s+/g, ' ')), values })
    }
  }
  assert(rules.length > 0, `${file} has no rules for small screens`)
  return rules
}

// What a selector's rules set a property to: the last one counts.
function valueOf(rules, selector, property) {
  return rules.filter(rule => rule.selectors.includes(selector) && property in rule.values).map(rule => rule.values[property]).pop()
}

const phone = phoneRules('assets/css/input.css')

// The notice about an imported account's missing passwords scrolls when the
// screen is short. At its full height it left no room for the form, where the
// passwords go.
const notice = '.account-wizard-dialog [data-edit-account-reconnect-pending]'
assert.match(valueOf(phone, notice, 'max-height') || '', /100dvh/, 'the notice gets smaller with the screen')
assert.equal(valueOf(phone, notice, 'overflow-y'), 'auto', 'and what is cut can be scrolled to')

// The notice says which steps are marked with "!". A step's cell has no room
// for its description, and hiding that by its text size hid the mark too.
const mark = read('internal/views/settings.templ').match(/<span class="([^"]+)" data-reconnect-mark=/)
assert(mark, 'settings.templ has the mark of a step that needs a password')
for (const { selectors, values } of phone) {
  if (values.display !== 'none') continue
  for (const selector of selectors) {
    const hidden = selector.match(/\.account-wizard-step \.(\S+)$/)
    if (hidden) assert(!mark[1].split(' ').includes(hidden[1].replace(/\\/g, '')), `${selector} hides the mark as well`)
  }
}

// The wizard's buttons go on a second line when they don't fit beside Back, as
// three with long names don't. They used to run off the screen.
const buttons = '.account-wizard-dialog .account-wizard-card-footer > [data-wizard-footer-step]'
assert.equal(valueOf(phone, buttons, 'flex-wrap'), 'wrap', 'the row of buttons wraps')
assert.equal(valueOf(phone, buttons + ' > div', 'display'), 'contents', 'and each button of the group beside Back can move on its own')

// Express puts a dialog's title in the bar across its top, by placing it
// against the dialog. These dialogs keep their header at the top while they
// scroll, which made the header what the title was placed against: it ended
// up below the bar, white on grey.
const header = '.mobile-page-dialog > [data-slot="dialog-panel"] > :first-child'
assert.equal(valueOf(phone, header, 'position'), 'sticky', 'the header stays at the top')
assert.equal(valueOf(phoneRules('assets/css/themes/express.css'), 'html:root[data-theme="express"] ' + header, 'position'), 'static', "Express's title is placed against the dialog")

// Only the dialog's own close button goes in the corner. A Cancel or Close in
// the footer has the same data-slot, and was drawn on top of it.
const panel = '.mobile-page-dialog > [data-slot="dialog-panel"]'
const corner = phone.filter(({ values }) => values.position === 'fixed').flatMap(rule => rule.selectors).filter(s => s.includes('.mobile-page-dialog') && s.endsWith('[data-slot="dialog-close"]'))
assert.deepEqual(corner, [panel + ' > [data-slot="dialog-close"]'], "only the dialog's own close button is in the corner")

// A dialog taller than the screen scrolls, or its last buttons are out of reach.
assert.equal(valueOf(phone, panel, 'max-height'), '100%', 'the dialog ends where the screen does')
assert.equal(valueOf(phone, panel, 'overflow-y'), 'auto', 'and scrolls')

console.log('phone dialog tests passed')
