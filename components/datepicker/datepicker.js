// Gofer's date picker (datepicker.templ): the button shows the calendar
// field's date in the user's date format, and a choice in the calendar
// closes the popover.
(function () {
  "use strict";

  const ROOT = '[data-slot="date-picker"]';
  const FIELD = "[data-templ-calendar-input]";

  // The date as the server writes it (i18n.DateFormatter.Date): Gofer's
  // date helper when the page has it, else the language's medium date.
  function shownDate(value) {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value || "");
    if (!m) return "";
    const date = new Date(Date.UTC(+m[1], +m[2] - 1, +m[3], 12));
    if (window.goferDates) return window.goferDates.date(date, "UTC");
    try {
      return new Intl.DateTimeFormat(document.documentElement.lang || undefined, { dateStyle: "medium", timeZone: "UTC" }).format(date);
    } catch {
      return value;
    }
  }

  function show(root) {
    const field = root.querySelector(FIELD);
    const span = root.querySelector('[data-slot="date-picker-value"]');
    if (!field || !span) return;
    const text = shownDate(field.value);
    span.textContent = text || span.getAttribute("data-templ-placeholder") || "";
    span.toggleAttribute("data-placeholder", !text);
  }

  // A choice, or a script that sets the field and fires input.
  document.addEventListener("input", (e) => {
    if (!(e.target instanceof Element) || !e.target.matches(FIELD)) return;
    const root = e.target.closest(ROOT);
    if (root) show(root);
  });

  document.addEventListener("calendar-select", (e) => {
    const root = e.target instanceof Element && e.target.closest(ROOT);
    const content = root && root.querySelector('[data-slot="popover-content"]');
    if (content && window.templ?.popover) window.templ.popover.close(content);
  });

  // The calendar empties its field on a form's reset (calendar.js).
  document.addEventListener("reset", (e) => {
    if (!(e.target instanceof HTMLFormElement)) return;
    const form = e.target;
    queueMicrotask(() => form.querySelectorAll(ROOT).forEach(show));
  });
})();
