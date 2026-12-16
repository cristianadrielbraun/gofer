(function () {
  "use strict";

  // Gofer: a "select all" checkbox (data-checkbox-group-parent) and the
  // checkboxes of its group (data-checkbox-group, set by Group and
  // GroupParent), as templUI's checkbox had them. The parent checks or
  // clears every box of its group; it shows checked when all are, and mixed
  // when only some are. Each box redraws itself through baseui/mirror.js.

  const MEMBER = "input[data-checkbox-group]";

  function boxes(group) {
    const escaped = CSS.escape(group);
    return {
      parent: document.querySelector('input[data-checkbox-group="' + escaped + '"][data-checkbox-group-parent]'),
      children: document.querySelectorAll('input[data-checkbox-group="' + escaped + '"]:not([data-checkbox-group-parent])'),
    };
  }

  function updateParent(group) {
    const { parent, children } = boxes(group);
    if (!parent || !children.length) return;
    let checked = 0;
    children.forEach((box) => {
      if (box.checked) checked++;
    });
    parent.checked = checked === children.length;
    parent.indeterminate = checked > 0 && checked < children.length;
  }

  document.addEventListener("change", (e) => {
    const box = e.target;
    if (!box.matches || !box.matches(MEMBER)) return;
    const group = box.getAttribute("data-checkbox-group");
    if (box.hasAttribute("data-checkbox-group-parent")) {
      // Each member that changes tells its listeners (see below).
      boxes(group).children.forEach((child) => {
        child.checked = box.checked;
      });
    } else {
      updateParent(group);
    }
  });

  // A script that checks or clears a member tells the member's listeners,
  // as templUI's group did, so the parent and counts follow.
  window.templ.lifecycle.register(MEMBER + ":not([data-checkbox-group-parent])", {
    init: (box) =>
      window.templ.mirror(box, "checkbox-group", (name) => {
        if (name === "checked") box.dispatchEvent(new Event("change", { bubbles: true }));
      }),
  });

  // A group shows its parent's state as soon as its parent appears.
  window.templ.lifecycle.register(MEMBER + "[data-checkbox-group-parent]", {
    init: (parent) => updateParent(parent.getAttribute("data-checkbox-group")),
  });
})();
