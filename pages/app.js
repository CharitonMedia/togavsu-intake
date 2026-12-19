// The public forms kit owns answer parsing and the offline queue. This small
// adapter also saves when the frame does not load an HTMX runtime.
(function () {
  document.addEventListener("change", function (event) {
    var form = event.target.closest && event.target.closest("form.tv-form[hx-post]");
    if (!form || window.htmx) return;
    var body = new URLSearchParams();
    new FormData(form).forEach(function (value, key) {
      if (typeof value === "string") body.append(key, value);
    });
    form.querySelectorAll("[data-autosave-masked='1']").forEach(function (input) {
      if (!input.value) body.delete(input.name);
    });
    var headers = {"Content-Type": "application/x-www-form-urlencoded"};
    var csrf = form.querySelector("input[name=csrf]");
    if (csrf && csrf.value) headers["X-CSRF-Token"] = csrf.value;
    var url = form.getAttribute("hx-post");
    var raw = body.toString();
    // Preserve edit order even when the network completes requests out of order.
    form.intakeSave = (form.intakeSave || Promise.resolve()).then(async function () {
      try {
        var response = await fetch(url, {method: "POST", credentials: "include", headers: headers, body: raw});
        if (response.ok) return true;
      } catch (_) { /* The forms kit retries when the browser comes online. */ }
      if (window.TogavsuFormsOffline) window.TogavsuFormsOffline.enqueue(url, raw, headers);
      return false;
    });
  });
})();

// Context tokens last five minutes. When a page script asks the frame for a fresh one,
// the setup bar, the Customize buttons and their links move to the new token too, so a
// layout change after the refresh still goes through and comes back to this screen.
(function () {
  if (window.parent === window) return;
  var coreOrigin = new URL(document.baseURI).origin;
  function retoken(value, token) {
    try {
      var u = new URL(value, document.baseURI);
      if (!u.searchParams.has("context")) return value;
      u.searchParams.set("context", token);
      return u.pathname + u.search + u.hash;
    } catch (_) {
      return value;
    }
  }
  window.addEventListener("message", function (event) {
    if (event.source !== window.parent || event.origin !== coreOrigin || !event.data) return;
    if (event.data.type !== "togavsu:context.token" || typeof event.data.token !== "string" || !event.data.token) return;
    var token = event.data.token;
    document.querySelectorAll('#page-setups input[name="context"], form.panel-op input[name="context"]').forEach(function (input) { input.value = token; });
    document.querySelectorAll('#page-setups input[name="back"], form.panel-op input[name="back"]').forEach(function (input) { input.value = retoken(input.value, token); });
    document.querySelectorAll("a#edit-layout, a#edit-done").forEach(function (a) { a.setAttribute("href", retoken(a.getAttribute("href"), token)); });
  });
})();
