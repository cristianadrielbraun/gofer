const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// Tooltips, menus and selects find their trigger when they mount. A long
// conversation has hundreds of them, so each looks next to where it was
// declared first (portal.findNear in components/baseui/portal.js) and
// searches the whole page only when the trigger isn't there.
const source = fs.readFileSync(path.join(__dirname, '../components/baseui/portal.js'), 'utf8')

let pageSearches = 0
let elsewhere = null
const document = {
  body: {},
  querySelector() { pageSearches++; return elsewhere },
  addEventListener() {},
}
const window = { templ: {} }
vm.runInNewContext(source, { window, document })
const { findNear } = window.templ.portal
assert.equal(typeof findNear, 'function', 'portal.findNear exists')

// A trigger, and beside it the portal wrapper holding the portal node and
// the content, all inside one row.
const trigger = { id: 'trigger' }
const selector = '[data-templ-controls="menu-1"]'
const row = { querySelector(sel) { return sel === selector ? trigger : null } }
const wrapper = { parentElement: row }
const portalNode = { parentNode: wrapper }
const content = { closest(sel) { assert.equal(sel, '[data-base-ui-portal]'); return portalNode } }

pageSearches = 0
assert.equal(findNear(content, selector), trigger, 'finds the trigger beside the content')
assert.equal(pageSearches, 0, 'without searching the whole page')

// Once open, the portal node sits at the end of <body>, and its owner is
// still the wrapper where it was declared.
portalNode.parentNode = document.body
portalNode._templPortalOwner = wrapper
pageSearches = 0
assert.equal(findNear(content, selector), trigger, 'finds it while the content is portaled')
assert.equal(pageSearches, 0, 'still without searching the whole page')

// A trigger declared somewhere else is found in the whole page.
elsewhere = { id: 'far-away' }
assert.equal(findNear(content, '[data-templ-controls="menu-2"]'), elsewhere, 'falls back to the whole page')
assert.equal(pageSearches, 1)

// Content outside any portal node is looked for in the whole page.
assert.equal(findNear({ closest: () => null }, selector), elsewhere)

// The components that look for their trigger on mount use it.
for (const file of ['components/tooltip/tooltip.js', 'components/baseui/menu_root.js', 'components/select/select.js']) {
  const code = fs.readFileSync(path.join(__dirname, '..', file), 'utf8')
  const fn = code.slice(code.indexOf('function triggerFor('), code.indexOf('}', code.indexOf('function triggerFor(')))
  assert.match(fn, /window\.templ\.portal\.findNear\(content,/, file + ' looks near the content first')
}

console.log('Triggers are found next to their content before searching the page.')
