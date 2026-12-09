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
