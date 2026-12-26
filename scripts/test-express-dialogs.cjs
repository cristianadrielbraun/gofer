// Express puts a title strip above a dialog's content. A dialog whose content
// is limited to part of the window's height has to take the strip off that
// limit, or the buttons at its bottom end up outside it.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

const root = path.join(__dirname, '..')
const views = path.join(root, 'internal/views')
const css = fs.readFileSync(path.join(root, 'assets/css/themes/express.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

// The limit Express gives the content of each dialog, by class or id.
const limits = {}
for (const [, selectors, values] of css.matchAll(/([^{}]+)\{([^{}]*--xp-caption-strip[^{}]*)\}/g)) {
  const limit = values.match(/max-height:\s*([^;]+);/)
  if (!limit) continue
  for (const selector of selectors.split(',').map(s => s.trim())) {
    const dialog = selector.match(/([.#][\w-]+)(?::not\([^)]*\))? > \[data-slot="dialog-panel"\]$/)
    if (dialog) limits[dialog[1]] = limit[1].replace(/\s+/g, '')
  }
}

let found = 0
for (const file of fs.readdirSync(views)) {
  if (!/\.(templ|go)$/.test(file) || /_(templ|test)\.go$/.test(file)) continue
  const lines = fs.readFileSync(path.join(views, file), 'utf8').split('\n')
  lines.forEach((line, i) => {
    const limit = line.match(/\[data-slot=dialog-panel\]\]:max-h-\[([^\]]+)\]/)
    if (!limit) return
    found++
    // The dialog's own classes and, just above them, its id.
    const nearby = lines.slice(Math.max(0, i - 2), i + 1).join('\n')
    const names = [...nearby.matchAll(/"([^"]*)"/g)].flatMap(text => text[1].split(/\s+/)).map(name => '.' + name)
    const id = nearby.match(/ID: "([^"]+)"/)
    if (id) names.push('#' + id[1])
    const name = names.find(name => name in limits)
    const where = `${file}:${i + 1}`
    assert(name, `${where} limits a dialog's height, but express.css doesn't make room for the title strip`)
    const height = limit[1].replace(/^calc\((.*)\)$/, '$1')
    assert.equal(limits[name], `calc(${height}-var(--xp-caption-strip))`, `${where}: ${name} takes the strip off its own limit`)
  })
}
assert(found >= 10, `found ${found} dialogs with a limited height`)

console.log('express dialog tests passed')
