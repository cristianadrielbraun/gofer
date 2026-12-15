// Gofer's own. A trigger wrapped around its control with display: contents
// (a tooltip trigger span, like templUI's) has no box: it is measured by its
// largest child instead, the one templUI's popover pointed at. Every other
// element is its own box.
(function () {
  "use strict";

  function contentsAnchor(element) {
    if (!(element instanceof Element) || getComputedStyle(element).display !== "contents") return element;
    let anchor = element;
    let largest = 0;
    for (const child of element.children) {
      const rect = child.getBoundingClientRect();
      const area = rect.width * rect.height;
      if (area > largest) {
        largest = area;
        anchor = child;
      }
    }
    return anchor === element ? element : contentsAnchor(anchor);
  }

  window.templ = window.templ || {};
  window.templ.contentsAnchor = contentsAnchor;
})();
