// Gofer: scripts set .checked, .disabled and .indeterminate on form inputs
// directly, as they would on a native control. v2's checkbox, switch and
// radio draw a span beside a hidden input and redraw it on change events, so
// such a write would leave the span showing the old state. mirror(input,
// sync) makes those writes, and a disabled or aria-label attribute set by a
// script or an htmx swap, call sync as well. Like a native control it fires no change
// event: listeners hear only what the person did.
//
// mirror(input, key, fn) adds fn under key, so a part that sets up again
// replaces its own listener instead of adding a second; fn gets the name of
// the property that changed.
(function () {
  "use strict";

  const PROPS = ["checked", "disabled", "indeterminate"];
  const descriptors = {};
  for (const name of PROPS) {
    descriptors[name] = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, name);
  }

  function notify(input, name) {
    for (const fn of Object.values(input._goferMirror)) fn(name);
  }

  const attributeObserver = new MutationObserver((records) => {
    for (const record of records) notify(record.target, record.attributeName);
  });

  function mirror(input, key, fn) {
    const first = !input._goferMirror;
    if (first) input._goferMirror = {};
    input._goferMirror[key] = fn;
    if (!first) return;
    for (const name of PROPS) {
      const descriptor = descriptors[name];
      Object.defineProperty(input, name, {
        configurable: true,
        get() {
          return descriptor.get.call(this);
        },
        set(value) {
          const before = descriptor.get.call(this);
          descriptor.set.call(this, value);
          if (before !== descriptor.get.call(this)) notify(this, name);
        },
      });
    }
    attributeObserver.observe(input, { attributes: true, attributeFilter: ["disabled", "aria-label"] });
  }

  // syncDisabled shows the input's disabled state on the control drawn for
  // it, as v2 renders a disabled one: out of the tab order while disabled,
  // back to the tab stop it had once enabled. A roving radio keeps its tab
  // stop to the group's script.
  function syncDisabled(root, input, keepTabIndex) {
    const disabled = input.disabled;
    if (root.hasAttribute("data-disabled") === disabled) return;
    root.toggleAttribute("data-disabled", disabled);
    if (disabled) root.setAttribute("aria-disabled", "true");
    else root.removeAttribute("aria-disabled");
    root.querySelectorAll("[data-slot]").forEach((part) => part.toggleAttribute("data-disabled", disabled));
    if (keepTabIndex) return;
    if (disabled) {
      root._goferTabIndex = root.tabIndex;
      root.tabIndex = -1;
    } else {
      root.tabIndex = root._goferTabIndex ?? 0;
    }
  }

  // moveLabel moves an aria-label a script set on the hidden input, as on a
  // native control, to the control people reach (mail's and contacts'
  // "Select all" say "Deselect all" once something is selected).
  function moveLabel(root, input) {
    const label = input.getAttribute("aria-label");
    if (label === null) return;
    root.setAttribute("aria-label", label);
    input.removeAttribute("aria-label");
  }

  window.templ = window.templ || {};
  window.templ.mirror = mirror;
  window.templ.syncDisabled = syncDisabled;
  window.templ.moveLabel = moveLabel;
})();
