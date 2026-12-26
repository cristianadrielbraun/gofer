// Express shows open and selected rows of the mail and contacts lists in white
// on blue. input.css comes after express.css and has colors of its own for
// some of these rows, so Express's rules have to be more specific, or white
// text ends up on a pale row and blue text on a blue one.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

const css = path.join(__dirname, '../assets/css')
const read = file => fs.readFileSync(path.join(css, file), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

// split cuts a selector list at the commas outside parentheses.
function split(list) {
  const parts = ['']
  let depth = 0
  for (const char of list) {
    if (char === '(') depth++
    if (char === ')') depth--
    if (char === ',' && depth === 0) parts.push('')
    else parts[parts.length - 1] += char
  }
  return parts.map(part => part.trim())
}

// weight is a selector's specificity as one number: ids, then classes,
// attributes and pseudo-classes, then elements.
function weight(selector) {
  let sum = 0
  let rest = selector
  for (let match; (match = rest.match(/:(is|not|has|where)\(/));) {
    let end = match.index + match[0].length
    for (let depth = 1; depth > 0; end++) depth += { '(': 1, ')': -1 }[rest[end]] || 0
    const inner = rest.slice(match.index + match[0].length, end - 1)
    if (match[1] !== 'where') sum += Math.max(...split(inner).map(weight))
    rest = rest.slice(0, match.index) + rest.slice(end)
  }
  const take = pattern => {
    const found = rest.match(pattern) || []
    rest = rest.replace(pattern, ' ')
    return found.length
  }
  const elements = take(/::[\w-]+/g)
  const classes = take(/\[[^\]]*\]/g)
  return sum + take(/#[\w-]+/g) * 10000 + (classes + take(/[.:][\w-]+/g)) * 100 + elements + take(/[a-z][\w-]*/g)
}

assert.equal(weight('html[data-theme="x"] #a .b > a:is(.c, #d):not([e]) span'), 20303)

function rules(file) {
  return [...read(file).matchAll(/([^{};]+)\{([^{}]*)\}/g)].map(([, list, body]) => ({ selectors: split(list), body }))
}

const express = rules('themes/express.css').filter(rule => rule.selectors.some(selector => selector.endsWith('.envelope-active') || selector.includes('.envelope-active :is(span')))
const blue = express.find(rule => /background: var\(--xp-select\)/.test(rule.body) && rule.selectors.includes('[data-theme="express"] .envelope-active')).selectors
const white = express.find(rule => /^\s*color: inherit;\s*$/.test(rule.body)).selectors
const heaviest = selectors => Math.max(0, ...selectors.map(weight))
const shared = rules('input.css')

// What keeps a light face on a blue row keeps its dark text.
for (const selector of white) {
  for (const face of ['[data-avatar-fallback]', '.mail-list-card-account', '[data-mail-card-field="home"]']) {
    assert(selector.match(/:not\((.*)\)$/)?.[1].includes(face), `${face} turns white on its light background: ${selector}`)
  }
}

// Unread table rows have their text, and their conversation's count, in the
// accent color, which is the blue of a selected row.
const unread = shared.filter(rule => /(^|\s)color:/.test(rule.body)).flatMap(rule => rule.selectors).filter(selector => selector.includes('.mail-list-table-row[data-is-read="false"]') && !selector.includes(':not([data-mail-selected])'))
assert(unread.length >= 3, `found ${unread.length} colors for unread table rows`)
const rows = { open: '> a:is(.envelope-active, [data-mail-selected])', selected: '.mail-list-item[data-mail-selected] > a' }
for (const [state, row] of Object.entries(rows)) {
  const texts = white.filter(selector => selector.includes(row) && selector.includes('[data-thread-toggle]'))
  assert(heaviest(texts) > heaviest(unread), `an unread table row that is ${state} keeps blue text on blue`)
}

// Phones tint open and selected cards.
const tints = shared.filter(rule => /background:/.test(rule.body)).flatMap(rule => rule.selectors)
for (const state of ['> a.mail-list-card.envelope-active', '[data-mail-selected] > a.mail-list-card']) {
  const phone = tints.filter(selector => selector.startsWith('#mail-list') && selector.endsWith(state))
  assert.equal(phone.length, 1, `the phone's tint for ${state}`)
  assert(heaviest(blue.filter(selector => selector.endsWith(state))) > heaviest(phone), `white text on the phone's pale card: ${state}`)
}

// The messages of an expanded conversation have a background of their own,
// and another under the pointer.
const messages = tints.filter(selector => /\.thread-sub-item a(:hover)?$/.test(selector))
assert(messages.some(selector => selector.startsWith('[data-view-mode="table"]')), "found no background for a conversation's messages in the table")
assert(heaviest(blue.filter(selector => selector.endsWith('.thread-sub-item > a.envelope-active'))) > heaviest(messages), 'white text on the pale row of an open message in a conversation')

console.log('express selected row tests passed')
