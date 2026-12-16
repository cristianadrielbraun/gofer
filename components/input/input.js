(function () {
  "use strict";

  // Gofer: the button beside a password field shows or hides what was typed
  // (templUI's input had it; v2's doesn't).
  document.addEventListener("click", (e) => {
    const button = e.target.closest && e.target.closest("[data-input-toggle-password]");
    if (!button) return;
    const input = document.getElementById(button.getAttribute("data-input-toggle-password"));
    if (!input) return;
    const shown = input.type === "password";
    input.type = shown ? "text" : "password";
    button.querySelectorAll("[data-input-password-shown]").forEach((icon) => {
      icon.classList.toggle("hidden", icon.getAttribute("data-input-password-shown") !== String(shown));
    });
  });
})();
