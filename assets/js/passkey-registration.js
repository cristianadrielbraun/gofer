(() => {
  const decodeBase64URL = (value) => {
    const normalized = value.replace(/-/g, "+").replace(/_/g, "/");
    const padded = normalized + "=".repeat((4 - (normalized.length % 4)) % 4);
    const binary = window.atob(padded);
    return Uint8Array.from(binary, (character) => character.charCodeAt(0));
  };

  const encodeBase64URL = (value) => {
    const bytes = new Uint8Array(value);
    let binary = "";
    for (const byte of bytes) {
      binary += String.fromCharCode(byte);
    }
    return window.btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
  };

  const parseCreationOptions = (options) => {
    if (window.PublicKeyCredential?.parseCreationOptionsFromJSON) {
      return {
        ...options,
        publicKey: window.PublicKeyCredential.parseCreationOptionsFromJSON(options.publicKey),
      };
    }
    const parsed = { ...options, publicKey: { ...options.publicKey } };
    parsed.publicKey.challenge = decodeBase64URL(parsed.publicKey.challenge);
    parsed.publicKey.user = {
      ...parsed.publicKey.user,
      id: decodeBase64URL(parsed.publicKey.user.id),
    };
    if (parsed.publicKey.excludeCredentials) {
      parsed.publicKey.excludeCredentials = parsed.publicKey.excludeCredentials.map((credential) => ({
        ...credential,
        id: decodeBase64URL(credential.id),
      }));
    }
    return parsed;
  };

  const serializeCredential = (credential) => {
    if (typeof credential.toJSON === "function") {
      return credential.toJSON();
    }
    const response = {
      clientDataJSON: encodeBase64URL(credential.response.clientDataJSON),
      attestationObject: encodeBase64URL(credential.response.attestationObject),
    };
    if (typeof credential.response.getTransports === "function") {
      response.transports = credential.response.getTransports();
    }
    if (typeof credential.response.getAuthenticatorData === "function") {
      response.authenticatorData = encodeBase64URL(credential.response.getAuthenticatorData());
    }
    if (typeof credential.response.getPublicKey === "function") {
      const publicKey = credential.response.getPublicKey();
      if (publicKey) {
        response.publicKey = encodeBase64URL(publicKey);
      }
    }
    if (typeof credential.response.getPublicKeyAlgorithm === "function") {
      response.publicKeyAlgorithm = credential.response.getPublicKeyAlgorithm();
    }
    return {
      id: credential.id,
      rawId: encodeBase64URL(credential.rawId),
      type: credential.type,
      authenticatorAttachment: credential.authenticatorAttachment || undefined,
      clientExtensionResults: credential.getClientExtensionResults(),
      response,
    };
  };

  const readError = async (response, fallback) => {
    try {
      const payload = await response.json();
      return payload.error || fallback;
    } catch (_) {
      return fallback;
    }
  };

  // register makes a passkey in the browser: start asks the server for the
  // options, the browser makes the passkey, and finish saves it, answering
  // with where to go next. Status shows how it's going, and control is
  // disabled meanwhile.
  const register = async ({ startPath, finishPath, startCsrf, finishCsrf, body, status, control, fallbackRedirect }) => {
    if (!window.PublicKeyCredential || !navigator.credentials?.create) {
      status.textContent = goferT("js.settings.passkey.unsupported");
      return;
    }
    control.disabled = true;
    status.textContent = goferT("js.settings.passkey.waiting");
    try {
      const startHeaders = { "Content-Type": "application/x-www-form-urlencoded;charset=UTF-8" };
      if (startCsrf) startHeaders["X-CSRF-Token"] = startCsrf;
      const start = await fetch(startPath, {
        method: "POST",
        credentials: "same-origin",
        headers: startHeaders,
        body,
      });
      if (!start.ok) {
        throw new Error(await readError(start, goferT("js.settings.passkey.start_failed")));
      }
      const options = parseCreationOptions(await start.json());
      const credential = await navigator.credentials.create(options);
      if (!credential) {
        throw new Error(goferT("js.settings.passkey.none_created"));
      }
      status.textContent = goferT("js.settings.passkey.saving");
      const finishHeaders = { "Content-Type": "application/json" };
      if (finishCsrf) finishHeaders["X-CSRF-Token"] = finishCsrf;
      const finish = await fetch(finishPath, {
        method: "POST",
        credentials: "same-origin",
        headers: finishHeaders,
        body: JSON.stringify(serializeCredential(credential)),
      });
      if (!finish.ok) {
        throw new Error(await readError(finish, goferT("js.settings.passkey.save_failed")));
      }
      const result = await finish.json();
      window.location.assign(result.redirect || fallbackRedirect);
    } catch (error) {
      if (error?.name === "NotAllowedError") {
        status.textContent = goferT("js.settings.passkey.cancelled");
      } else {
        status.textContent = error?.message || goferT("js.settings.passkey.add_failed");
      }
      control.disabled = false;
    }
  };

  const bindRegistrationForm = (form) => {
    if (form.dataset.passkeyBound === "true") return;
    form.dataset.passkeyBound = "true";
    form.addEventListener("submit", (event) => {
      event.preventDefault();
      register({
        startPath: form.dataset.startPath,
        finishPath: form.dataset.finishPath,
        startCsrf: form.dataset.startCsrf,
        finishCsrf: form.dataset.finishCsrf,
        body: new URLSearchParams(new FormData(form)),
        status: form.querySelector("[data-passkey-status]"),
        control: form.querySelector("button[type='submit']"),
        fallbackRedirect: "/settings/security?passkey_added=1",
      });
    });
  };

  // The reset page's "Add a passkey instead" button makes one with the reset
  // token typed in its form, in place of a signed-in session. It sends only
  // the token, not the password fields beside it.
  const bindResetButton = (button) => {
    if (button.dataset.passkeyBound === "true") return;
    button.dataset.passkeyBound = "true";
    button.addEventListener("click", () => {
      const form = button.form;
      const token = form?.elements.namedItem("token");
      if (!token || !token.reportValidity()) return;
      register({
        startPath: button.dataset.startPath,
        finishPath: button.dataset.finishPath,
        body: new URLSearchParams({ token: token.value }),
        status: form.querySelector("[data-passkey-status]"),
        control: button,
        fallbackRedirect: "/login",
      });
    });
  };

  const bind = (root = document) => {
    root.querySelectorAll("[data-passkey-registration]").forEach(bindRegistrationForm);
    root.querySelectorAll("[data-passkey-reset]").forEach(bindResetButton);
  };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", () => bind());
  } else {
    bind();
  }
  document.addEventListener("htmx:afterSwap", (event) => bind(event.target));
})();
