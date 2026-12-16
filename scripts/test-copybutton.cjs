// Tests components/copybutton/copybutton.js: a copy button copies its
// target's text exactly as shown (a token shown once, a device code), and
// the text beside it says "Copied!" in the page's language for a moment.
const fs = require("fs");
const path = require("path");
const vm = require("vm");
const assert = require("assert");

const source = fs.readFileSync(path.join(__dirname, "..", "components", "copybutton", "copybutton.js"), "utf8");

function element(attrs = {}) {
  return {
    dataset: {},
    style: {},
    textContent: "",
    parentElement: null,
    attrs,
    children: [],
    closest(selector) {
      for (let node = this; node; node = node.parentElement) {
        if (node.matches(selector)) return node;
      }
      return null;
    },
    matches(selector) {
      if (selector === ".inline-block") return this.attrs.class === "inline-block";
      const attr = selector.replace(/^\[|\]$/g, "");
      return Object.prototype.hasOwnProperty.call(this.attrs, attr);
    },
    querySelector(selector) {
      for (const child of this.children) {
        if (child.matches(selector)) return child;
        const found = child.querySelector(selector);
        if (found) return found;
      }
      return null;
    },
    append(...children) {
      for (const child of children) {
        child.parentElement = this;
        this.children.push(child);
      }
      return this;
    },
  };
}

// The markup the copy buttons in the admin dialogs render: a row holding the
// "Copy details" text and the button, the textarea it copies from beside it.
function page(target) {
  const row = element();
  const holder = element();
  const tooltip = element({ "data-templ-copy-tooltip-text": "" });
  tooltip.textContent = "Copy details";
  const wrapper = element({ "data-templ-copy-button": "", class: "inline-block" });
  wrapper.dataset.templTargetId = "invitation-details";
  const button = element();
  const clipboardIcon = element({ "data-templ-copy-icon-clipboard": "" });
  const checkIcon = element({ "data-templ-copy-icon-check": "" });
  button.append(clipboardIcon, checkIcon);
  wrapper.append(button);
  holder.append(tooltip, wrapper);
  row.append(holder);
  return { target, tooltip, button, clipboardIcon, checkIcon };
}

async function run() {
  const target = { value: "  Username: alex\nCode: 4F7K-9QZD\n" };
  const dom = page(target);
  const copied = [];
  const timers = [];
  let clickHandler = null;
  const context = {
    console,
    window: { isSecureContext: true, goferT: (key) => (key === "js.common.copied" ? "¡Copiado!" : key) },
    navigator: { clipboard: { writeText: (text) => { copied.push(text); return Promise.resolve(); } } },
    document: {
      addEventListener: (type, handler) => { if (type === "click") clickHandler = handler; },
      getElementById: (id) => (id === "invitation-details" ? target : null),
    },
    setTimeout: (fn) => { timers.push(fn); return timers.length; },
  };
  context.window.navigator = context.navigator;
  vm.runInNewContext(source, context);
  assert.ok(clickHandler, "the script listens for clicks");

  clickHandler({ target: dom.button });
  await new Promise((resolve) => setImmediate(resolve));

  assert.deepStrictEqual(copied, ["Username: alex\nCode: 4F7K-9QZD"], "copies the target's text without the space around it");
  assert.strictEqual(dom.tooltip.textContent, "¡Copiado!", "says Copied! in the page's language");
  assert.strictEqual(dom.clipboardIcon.style.display, "none");
  assert.strictEqual(dom.checkIcon.style.display, "inline");

  timers.forEach((fn) => fn());
  assert.strictEqual(dom.tooltip.textContent, "Copy details", "puts the text back afterwards");
  assert.strictEqual(dom.clipboardIcon.style.display, "inline");
  assert.strictEqual(dom.checkIcon.style.display, "none");
}

run().then(() => console.log("copybutton tests passed"), (err) => { console.error(err); process.exit(1); });
