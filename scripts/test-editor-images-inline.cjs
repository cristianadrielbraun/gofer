// Images in the compose and signature editors sit in the line, as they do
// in the sent message and in mail apps, so text beside an image stays
// beside it. Tailwind's base styles make every image a block, which put the
// text after an image on a line of its own in the editor only.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

const css = fs.readFileSync(path.join(__dirname, '../assets/css/input.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const editorImage = /(\.compose-rich-editor|\[data-signature-editor\])\b[^,]*\bimg\b/
const rules = []
for (const match of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
  const selectors = match[1].split(',').map(s => s.trim().replace(/\s+/g, ' '))
  const display = (match[2].match(/(?:^|;)\s*display\s*:\s*([^;]+)/) || [])[1]
  rules.push({ selectors, display: display && display.trim() })
}

// The compose editor, which the Markdown Preview shares, and the signature
// editor both show their images inline.
for (const selector of ['.compose-rich-editor img', '[data-signature-editor] img']) {
  assert.ok(rules.some(rule => rule.selectors.includes(selector) && rule.display === 'inline'), `${selector} must be inline`)
}

// No rule makes them blocks again, inserted images included.
for (const rule of rules) {
  for (const selector of rule.selectors) {
    if (editorImage.test(selector)) assert.notEqual(rule.display, 'block', `${selector} shows its images as blocks`)
  }
}

console.log('editor images inline ok')
