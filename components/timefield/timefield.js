// Gofer: a time field (timefield.templ) is a combobox of the day's times.
// A time typed in its search box that the list doesn't offer first, such as
// 14:35, or 1435, or 2:35 pm, shows as an item of its own on top of the
// list, so Enter or a press chooses it. Once chosen it joins the list in its
// place, the way a time the server was given joins it there.
(function () {
  "use strict";

  const POPUP = '[data-slot="combobox-content"][data-time-field-content]';
  const ITEM = '[data-slot="combobox-item"]';
  const SEARCH = 'input[role="combobox"]';
  const TYPED = "data-time-field-typed-item";

  function two(n) {
    return String(n).padStart(2, "0");
  }

  // The words that mark a time AM or PM: the language's, then English's.
  function markers() {
    const t = window.goferT || ((key) => (key === "date.am" ? "AM" : "PM"));
    const words = [];
    [t("date.am"), "a.m.", "am", "a"].forEach((w) => words.push([String(w).toLowerCase(), "am"]));
    [t("date.pm"), "p.m.", "pm", "p"].forEach((w) => words.push([String(w).toLowerCase(), "pm"]));
    // The longest first, so "a.m." is taken before "a".
    return words.filter(([w]) => w).sort((a, b) => b[0].length - a[0].length);
  }

  // parse reads a typed time of day and returns it as the field posts it,
  // "15:04", or "" when the text isn't one. It reads 24-hour times ("14:35",
  // "1435", "14.35", "14h35", "9") and 12-hour ones with AM or PM before or
  // after them ("2:35 pm", "2pm", "下午2:35"). Without AM or PM a time is a
  // 24-hour one, on either clock.
  function parse(text) {
    let rest = String(text || "").trim().toLowerCase().replace(/\s+/g, " ");
    if (!rest) return "";
    let period = "";
    for (const [word, which] of markers()) {
      if (rest.endsWith(word)) {
        rest = rest.slice(0, -word.length).trim();
        period = which;
        break;
      }
      if (rest.startsWith(word)) {
        rest = rest.slice(word.length).trim();
        period = which;
        break;
      }
    }
    const match = rest.match(/^(\d{1,2})(?:\s*[:.h]\s*(\d{2})?)?$/) || rest.match(/^(\d{1,2})(\d{2})$/);
    if (!match) return "";
    let hour = Number(match[1]);
    const minute = match[2] ? Number(match[2]) : 0;
    if (minute > 59) return "";
    if (period) {
      if (hour < 1 || hour > 12) return "";
      hour = (hour % 12) + (period === "pm" ? 12 : 0);
    } else if (hour > 23) {
      return "";
    }
    return two(hour) + ":" + two(minute);
  }

  // A time's label on the user's clock, as the server writes it.
  function label(value) {
    const [hour, minute] = value.split(":").map(Number);
    return window.goferDates?.clockTime ? window.goferDates.clockTime(hour, minute) : value;
  }

  function listOf(popup) {
    return popup.querySelector('[data-slot="combobox-list"]');
  }

  // The listed times, without the typed one.
  function listed(popup) {
    return [...listOf(popup).querySelectorAll(ITEM)].filter((i) => !i.hasAttribute(TYPED));
  }

  function labelOf(item) {
    return item.getAttribute("data-templ-label") || item.textContent.trim();
  }

  function typedItem(popup) {
    return listOf(popup).querySelector(ITEM + "[" + TYPED + "]");
  }

  // A new item for value, a copy of the one the field renders for this.
  function makeItem(popup, value) {
    const template = popup.querySelector("template[data-time-field-typed]");
    const item = template.content.firstElementChild.cloneNode(true);
    item.id = popup.id + "-option-" + value;
    item.setAttribute("data-templ-value", value);
    item.removeAttribute("data-selected");
    item.setAttribute("aria-selected", "false");
    const check = item.querySelector(':scope > span[aria-hidden="true"]');
    if (check) check.hidden = true;
    item.querySelector(".select-item-text").textContent = label(value);
    return item;
  }

  // Runs before the combobox filters the list for text: the typed item
  // shows when text is a time and the first listed time the text finds is
  // another one (2:30 finds 12:30 AM first on a 12-hour clock).
  function showTyped(popup, text) {
    const query = text.trim().toLowerCase();
    const value = parse(text);
    const first = query && listed(popup).find((i) => labelOf(i).toLowerCase().includes(query));
    let item = typedItem(popup);
    if (!value || (first && first.getAttribute("data-templ-value") === value)) {
      item?.remove();
      return;
    }
    if (!item || item.getAttribute("data-templ-value") !== value) {
      item?.remove();
      item = makeItem(popup, value);
      item.id = popup.id + "-option-typed";
      item.setAttribute(TYPED, "");
      listOf(popup).prepend(item);
    }
    // The combobox finds items by their label: the typed text finds this
    // one, which shows the time on the user's clock.
    item.setAttribute("data-templ-label", query);
  }

  // After a choice: a typed time takes its place in the list, or the listed
  // item for it is the chosen one.
  function settle(popup, value) {
    const typed = typedItem(popup);
    if (!typed) return;
    const chosen = typed.getAttribute("data-templ-value") === value;
    typed.remove();
    if (!chosen) return;
    const items = listed(popup);
    if (!items.some((i) => i.getAttribute("data-templ-value") === value)) {
      const next = items.find((i) => (i.getAttribute("data-templ-value") || "") > value);
      listOf(popup).insertBefore(makeItem(popup, value), next || null);
    }
    window.templ.combobox.showValue(popup, value);
  }

  // The search's input event reaches the document's capture listeners before
  // the combobox's, which filters the list.
  document.addEventListener(
    "input",
    (e) => {
      const input = e.target;
      if (!(input instanceof Element) || !input.matches(SEARCH)) return;
      const popup = input.closest(POPUP);
      if (popup) showTyped(popup, input.value);
    },
    true,
  );

  // The combobox commits a choice with a change on the input that holds the
  // value, which names the list.
  document.addEventListener("change", (e) => {
    const input = e.target;
    if (!(input instanceof Element) || !input.hasAttribute("data-time-field-input")) return;
    const popup = document.getElementById(input.getAttribute("data-time-field-input"));
    if (popup?.matches(POPUP)) settle(popup, input.value);
  });

  // A typed time left without a choice goes before the list opens again.
  document.addEventListener(
    "combobox-open-change",
    (e) => {
      if (!e.detail?.open || !(e.target instanceof Element)) return;
      const id = e.target.getAttribute("data-templ-combobox-anchor") || e.target.getAttribute("data-templ-controls");
      const popup = id && document.getElementById(id);
      if (popup?.matches(POPUP)) typedItem(popup)?.remove();
    },
    true,
  );
})();
