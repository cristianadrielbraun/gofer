const assert = require("node:assert/strict")
const fs = require("node:fs")
const vm = require("node:vm")

const app = fs.readFileSync("assets/js/app.js", "utf8")
const source = app.match(/function setComposeAccount\([\s\S]*?\n}/)[0]
for (const pane of [true, false]) {
  const fields = {}
  const prefix = pane ? "compose-pane-" : "compose-"
  const context = {
    CSS: { escape: value => value },
    syncComposeAccountItems() {},
    document: {
      querySelector() { return null },
      querySelectorAll() { return [{dataset: {accountId: "work", accountEmail: "alex@example.com"}}] },
      getElementById(id) { return fields[id] ||= {} },
    },
  }
  vm.runInNewContext(source, context)
  // The account was already open when another tab added the shared sender.
  context.setComposeAccount({id: prefix + "form"}, "work", "sales-id", "sales@example.com")
  assert.equal(fields[prefix + "identity-id"].value, "sales-id")
  assert.equal(fields[prefix + "shared-from"].value, "sales@example.com")
  assert.equal(fields[prefix + "from-display"].textContent, "sales@example.com")
  context.setComposeAccount({id: prefix + "form"}, "work", "", "")
  assert.equal(fields[prefix + "shared-from"].value, "")
}

const context = { URLSearchParams }
vm.runInNewContext(app.match(/function composeSourceURL\([\s\S]*?\n}/)[0], context)
assert.equal(context.composeSourceURL({
  dataset: {emailId: "42", accountId: "work", messageId: "<same@example.com>"},
}), "/api/compose/source?email_id=42")
