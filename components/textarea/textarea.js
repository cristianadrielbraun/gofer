(function () {
  "use strict";

  // Gofer: a textarea with data-textarea-auto-resize grows with its text
  // (templUI's textarea had it). It sizes itself when it appears and on
  // every input.
  const AUTO = "textarea[data-textarea-auto-resize]";

  function fit(textarea) {
    textarea.style.height = textarea.style.minHeight || getComputedStyle(textarea).minHeight;
    // A hidden textarea has no scroll height yet; it fits on the first input.
    if (textarea.scrollHeight) textarea.style.height = textarea.scrollHeight + "px";
  }

  document.addEventListener("input", (e) => {
    if (e.target.matches && e.target.matches(AUTO)) fit(e.target);
  });

  window.templ.lifecycle.register(AUTO, { init: fit });
})();
