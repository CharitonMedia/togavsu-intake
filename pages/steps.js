// A questionnaire one section at a time. With no scripts, every section is on the page and
// Submit sends them together.
(function () {
  var form = document.querySelector("form[data-steps]");
  if (!form || form.querySelectorAll("[data-step]").length < 2) return;
  // The public questionnaire keeps each section as the visitor leaves it. In the portal
  // every change is already saved.
  var saveURL = form.getAttribute("data-steps");
  var busy = false;

  function sections() { return Array.prototype.slice.call(form.querySelectorAll("[data-step]")); }
  function wanted() { return decodeURIComponent(location.hash.replace(/^#part-/, "")); }

  function show(id, problem) {
    var all = sections();
    var at = Math.max(0, all.findIndex(function (s) { return s.getAttribute("data-step") === id; }));
    all.forEach(function (s, i) { s.hidden = i !== at; });
    var last = at === all.length - 1;
    form.querySelectorAll("[data-last]").forEach(function (e) { e.hidden = !last; });
    var nav = form.querySelector(".step-nav");
    nav.hidden = false;
    nav.querySelector("[data-go=back]").hidden = at === 0;
    nav.querySelector("[data-go=next]").hidden = last;
    nav.querySelector(".step-problem").textContent = problem || "";
    var head = form.querySelector(".step-head");
    if (!head) {
      head = document.createElement("div");
      head.className = "step-head";
      head.innerHTML = '<p class="step-count" tabindex="-1" role="status"></p><div class="step-bar" aria-hidden="true"><span></span></div>';
      form.insertBefore(head, all[0]);
    }
    head.querySelector(".step-count").textContent = "Part " + (at + 1) + " of " + all.length;
    head.querySelector(".step-bar span").style.width = Math.round((at + 1) * 100 / all.length) + "%";
    return all[at];
  }

  function go(id) {
    if (wanted() === id) show(id); else location.hash = "part-" + encodeURIComponent(id);
  }

  function missed() {
    return sections().find(function (s) { return s.querySelector(".tv-field-error"); });
  }

  // Sends every answer so far. The answer is the page as it now stands, so questions that
  // depend on this section are right in the next one.
  async function save(id) {
    var body = new URLSearchParams();
    new FormData(form).forEach(function (value, name) { if (typeof value === "string") body.append(name, value); });
    body.append("screen", id);
    var response = await fetch(saveURL, {method: "POST", credentials: "include", body: body});
    var page = new DOMParser().parseFromString(await response.text(), "text/html");
    var fresh = page.querySelector("form[data-steps]");
    if (!fresh) {
      var said = page.querySelector(".problem");
      throw new Error(said && said.textContent.trim() || "Your answers could not be saved. Check your connection and try again.");
    }
    form.replaceChildren.apply(form, Array.prototype.slice.call(fresh.childNodes).map(function (n) { return document.importNode(n, true); }));
    return response.ok;
  }

  form.addEventListener("click", async function (event) {
    var button = event.target.closest("[data-go]");
    if (!button || busy) return;
    var all = sections();
    var at = all.findIndex(function (s) { return !s.hidden; });
    var id = all[at].getAttribute("data-step");
    if (button.getAttribute("data-go") === "back") { go(all[at - 1].getAttribute("data-step")); return; }
    if (!saveURL) { go(all[at + 1].getAttribute("data-step")); return; }
    busy = true;
    button.disabled = true;
    try {
      if (await save(id)) {
        all = sections();
        at = all.findIndex(function (s) { return s.getAttribute("data-step") === id; });
        go(all[Math.min(at + 1, all.length - 1)].getAttribute("data-step"));
      } else {
        var field = show(id, "Please answer the questions marked above.").querySelector(".tv-field-error input:not([type=hidden]), .tv-field-error textarea, .tv-field-error select");
        if (field) field.focus();
      }
    } catch (error) {
      button.disabled = false;
      form.querySelector(".step-problem").textContent = error.message === "Failed to fetch" ? "Your answers could not be saved. Check your connection and try again." : error.message;
    }
    busy = false;
  });

  // Enter in a box moves on, as Save and continue does, until the last section.
  form.addEventListener("keydown", function (event) {
    var next = form.querySelector("[data-go=next]");
    if (event.key !== "Enter" || next.hidden || !event.target.matches("input") || event.target.type === "checkbox") return;
    event.preventDefault();
    next.click();
  });

  window.addEventListener("hashchange", function () {
    show(wanted());
    window.scrollTo(0, 0);
    form.querySelector(".step-count").focus({preventScroll: true});
  });

  var bad = missed();
  show(bad ? bad.getAttribute("data-step") : wanted());
})();
