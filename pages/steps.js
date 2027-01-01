// A questionnaire one section at a time. With no scripts, every section is on the page and
// Submit sends them together.
(function () {
  var form = document.querySelector("form[data-steps]");
  if (!form) return;

  // The answer to a question as the page stands, or undefined when it isn't on the page.
  function answer(name) {
    var group = form.querySelector('.tv-repeating[data-name="' + CSS.escape(name) + '"]');
    if (group) return Array.prototype.filter.call(group.children, function (c) { return c.matches(".tv-repeat-row"); });
    var found = Array.prototype.slice.call(form.querySelectorAll('[name="' + CSS.escape(name) + '"]'));
    if (!found.length) return undefined;
    var unknown = form.querySelector('input[type=checkbox][name="' + CSS.escape(name + ".__unknown") + '"]');
    if (unknown && unknown.checked) return null;
    var last = found[found.length - 1];
    if (last.type === "radio") { var on = found.find(function (f) { return f.checked; }); return on ? on.value : ""; }
    if (last.type === "checkbox") return String(last.checked);
    if (last.multiple) return Array.prototype.map.call(last.selectedOptions, function (o) { return o.value; });
    return last.value;
  }

  // Whether a condition holds, the way the server decides it. Undefined means this page
  // can't tell, and what the server drew stays.
  function holds(c, start) {
    var list = c.all || c.any;
    if (list && list.length) {
      var told = list.map(function (one) { return holds(one, start); });
      var settles = !c.all;
      if (told.indexOf(settles) >= 0) return settles;
      return told.indexOf(undefined) >= 0 ? undefined : !settles;
    }
    var is = answer((start || "") + c.field), want = c.value;
    if (is === undefined) return undefined;
    var unknown = is === null;
    var empty = !unknown && !is.length;
    function same() {
      if (unknown) return false;
      if (want === null || want === undefined) return empty;
      if (Array.isArray(want)) return want.map(String).join("\n") === [].concat(is).join("\n");
      if (typeof want === "number") return is !== "" && Number(is) === want;
      return String(is) === String(want);
    }
    function against(left) {
      var a = Number(left), b = Number(want);
      if (isNaN(a) || isNaN(b)) { a = String(left); b = String(want); if (!a || !b) return NaN; }
      return a < b ? -1 : a > b ? 1 : 0;
    }
    var order;
    switch (c.op) {
      case "exists": return unknown || !empty;
      case "notExists": return !unknown && empty;
      case "eq": return same();
      case "neq": return !same();
      case "in": return !unknown && [].concat(is).some(function (v) { return want.map(String).indexOf(String(v)) >= 0; });
      case "gt": case "lt": case "gte": case "lte":
        if (unknown || empty) return false;
        order = against(is);
        return c.op === "gt" ? order > 0 : c.op === "lt" ? order < 0 : c.op === "gte" ? order >= 0 : order <= 0;
      case "countEq": case "countNeq": case "countGt": case "countLt": case "countGte": case "countLte":
        order = against(Array.isArray(is) ? is.length : 0);
        return {countEq: order === 0, countNeq: order !== 0, countGt: order > 0, countLt: order < 0, countGte: order >= 0, countLte: order <= 0}[c.op];
    }
    return undefined;
  }

  // Shows the follow-ups and sections the answers call for, and switches the rest off.
  function ask() {
    form.querySelectorAll("[data-when]").forEach(function (part) {
      var yes = holds(JSON.parse(part.getAttribute("data-when")));
      if (yes === undefined) return;
      if (part.matches("[data-step]")) {
        part.toggleAttribute("data-off", !yes);
        part.firstElementChild.disabled = !yes;
        if (!yes) part.hidden = true;
      } else {
        part.disabled = part.hidden = !yes;
      }
    });
    // A follow-up inside one entry of a list depends on that entry's own answers.
    form.querySelectorAll("[data-row-when]").forEach(function (note) {
      var group = note.parentElement.querySelector('.tv-repeating[data-name="' + CSS.escape(note.getAttribute("data-rows")) + '"]');
      var rules = JSON.parse(note.getAttribute("data-row-when"));
      if (group) answer(note.getAttribute("data-rows")).forEach(function (row) {
        var start = note.getAttribute("data-rows") + "[" + row.getAttribute("data-index") + "].";
        Object.keys(rules).forEach(function (id) {
          var field = row.querySelector('.tv-field[data-field$="' + CSS.escape(id) + '"]');
          var yes = holds(rules[id], start);
          if (field && yes !== undefined) field.hidden = !yes;
        });
      });
    });
  }

  // The public questionnaire is kept by this page. In the portal every change is already
  // saved.
  var saveURL = form.getAttribute("data-steps");
  var busy = false;
  var single = form.querySelectorAll("[data-step]").length < 2;

  function sections() {
    return Array.prototype.slice.call(form.querySelectorAll("[data-step]")).filter(function (s) { return !s.hasAttribute("data-off"); });
  }
  function wanted() { return decodeURIComponent(location.hash.replace(/^#part-/, "")); }
  function idOf(section) { return section.getAttribute("data-step"); }
  function titleOf(section) {
    var title = section.querySelector(".tv-form-screen-title");
    return title ? title.textContent : section.getAttribute("data-title") || "Questions";
  }
  function make(tag, name, text) {
    var e = document.createElement(tag);
    if (name) e.className = name;
    if (text) e.textContent = text;
    return e;
  }

  // The questions of a section that are being asked, lists and all, but not what is in a
  // list.
  function asked(section) {
    return Array.prototype.filter.call(section.querySelectorAll(".tv-field"), function (f) {
      var type = f.getAttribute("data-type");
      return type !== "read-only" && type !== "hidden" && !f.parentElement.closest(".tv-field") && !f.closest("[hidden][data-when], [hidden].tv-when");
    });
  }

  // What the visitor answered, in words, or nothing.
  function said(field) {
    var type = field.getAttribute("data-type"), control = field.querySelector("input:not([type=hidden]), textarea, select");
    var unknown = field.querySelector(".tv-unknown input[type=checkbox]");
    if (unknown && unknown.checked && !unknown.closest(".tv-repeat-row")) return "I don't know";
    if (type === "repeating") {
      var n = field.querySelector(".tv-repeating").querySelectorAll(":scope > .tv-repeat-row").length;
      return n ? n + (n === 1 ? " entry" : " entries") : "";
    }
    if (type === "radio") { var on = field.querySelector("input[type=radio]:checked"); return on ? on.parentElement.textContent.trim() : ""; }
    if (type === "file") { var name = field.querySelector(".tv-file-name"); return name ? name.textContent : ""; }
    if (type === "address") return Array.prototype.map.call(field.querySelectorAll("input[type=text]"), function (i) { return i.value.trim(); }).filter(Boolean).join(", ");
    if (!control) return "";
    if (type === "boolean") return control.checked ? "Yes" : "";
    if (type === "masked") return control.value ? "Ends in " + control.value.slice(-4) : control.hasAttribute("data-kept") ? "Saved" : "";
    if (type === "select" || type === "multi-select") return Array.prototype.filter.call(field.querySelector("select").options, function (o) { return o.selected && o.value; }).map(function (o) { return o.textContent; }).join(", ");
    if (type === "date" && control.value) return new Date(control.value + "T12:00:00").toLocaleDateString("en-US", {year: "numeric", month: "long", day: "numeric"});
    return control.value.trim();
  }

  // A list of choices that can hold several is boxes to tick, not a list to hold a key in.
  function tickBoxes() {
    form.querySelectorAll("select[multiple]:not([data-ticks])").forEach(function (select) {
      select.setAttribute("data-ticks", "");
      var box = make("div", "tv-ticks");
      box.setAttribute("role", "group");
      var label = select.closest(".tv-field").querySelector("label");
      if (label) box.setAttribute("aria-label", label.textContent);
      Array.prototype.forEach.call(select.options, function (option) {
        var line = make("label", "tv-radio"), tick = make("input");
        tick.type = "checkbox";
        tick.checked = option.selected;
        tick.addEventListener("change", function (event) {
          event.stopPropagation();
          option.selected = tick.checked;
          select.dispatchEvent(new Event("change", {bubbles: true}));
        });
        line.append(tick, " " + option.textContent);
        box.append(line);
      });
      select.hidden = true;
      select.after(box);
    });
  }

  // The last part shows every answer, with a way back to each part. A form that ends in a
  // review of its own gets them there.
  function review() {
    var all = sections(), last = all[all.length - 1];
    if (!form.querySelector("[data-review]")) {
      var list = make("div", "review");
      list.setAttribute("data-review", "");
      if (!/review/i.test(idOf(last) + " " + titleOf(last))) {
        var part = make("section", "form-step");
        part.setAttribute("data-step", "review-answers");
        part.setAttribute("data-title", "Review and submit");
        part.append(make("h2", "tv-form-screen-title", "Review and submit"), make("p", "tv-readonly", "Look over your answers before you send them. Press Edit beside any part to change it."));
        last.after(part);
        last = part;
      }
      last.append(list);
    }
  }
  function fillReview() {
    var list = form.querySelector("[data-review]");
    list.replaceChildren();
    sections().forEach(function (s) {
      if (s.contains(list)) return;
      var head = make("div", "review-head"), edit = make("button", "quiet", "Edit"), lines = make("dl");
      edit.type = "button";
      edit.setAttribute("data-part", idOf(s));
      edit.setAttribute("aria-label", "Edit " + titleOf(s));
      head.append(make("h3", "", titleOf(s)), edit);
      asked(s).forEach(function (f) {
        var words = said(f), label = f.querySelector("label");
        if (!words) return;
        lines.append(make("dt", "", label ? label.textContent.replace(/\s*\*\s*$/, "") : ""), make("dd", "", words.length > 160 ? words.slice(0, 157) + "..." : words));
      });
      list.append(head, lines.children.length ? lines : make("p", "hint", "Nothing filled in yet."));
    });
  }

  // Every part by name, with what is answered, so a visitor can go straight to one.
  function outline(at) {
    var box = form.querySelector(".step-list"), ol = make("ol");
    sections().forEach(function (s, i) {
      var li = make("li"), b = make("button", "", titleOf(s)), all = asked(s), done = all.filter(said).length;
      b.type = "button";
      b.setAttribute("data-part", idOf(s));
      if (i === at) b.setAttribute("aria-current", "step");
      if (all.length) b.setAttribute("data-done", done === all.length ? "all" : done ? "some" : "none");
      if (all.length) b.append(make("span", "sr", done === all.length ? ", all answered" : ", " + done + " of " + all.length + " answered"));
      li.append(b);
      ol.append(li);
    });
    box.replaceChildren(box.firstElementChild, ol);
  }

  function show(id, problem) {
    var all = sections();
    var at = Math.max(0, all.findIndex(function (s) { return idOf(s) === id; }));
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
      head = make("div", "step-head");
      head.innerHTML = '<p class="step-count" tabindex="-1" role="status"></p><p class="step-saved" role="status"></p><div class="step-bar" aria-hidden="true"><span></span></div><details class="step-list"><summary>See every part</summary></details>';
      form.insertBefore(head, all[0]);
      head.querySelector(".step-list").open = window.matchMedia("(min-width: 78rem)").matches;
    }
    var share = Math.round((at + 1) * 100 / all.length);
    head.querySelector(".step-count").textContent = "Part " + (at + 1) + " of " + all.length + " (" + share + "%)";
    head.querySelector(".step-bar span").style.width = share + "%";
    head.querySelector(".step-saved").textContent = savedWords;
    outline(at);
    if (all[at].querySelector("[data-review]")) fillReview();
    var place = form.querySelector("input[name=at_screen]");
    if (!place) {
      place = make("input");
      place.type = "hidden";
      place.name = "at_screen";
      form.append(place);
    }
    place.value = idOf(all[at]);
    return all[at];
  }

  function go(id) {
    if (wanted() === id) show(id); else location.hash = "part-" + encodeURIComponent(id);
  }

  function missed() {
    return sections().find(function (s) { return s.querySelector(".tv-field-error"); });
  }

  function typed() {
    var body = new URLSearchParams();
    new FormData(form).forEach(function (value, name) { if (typeof value === "string") body.append(name, value); });
    return body;
  }

  // Answers are also kept a few seconds after they change, and when the page is left, so a
  // visitor who stops in the middle of a part loses nothing. The page isn't drawn again.
  var savedWords = "", waiting = null, pending = Promise.resolve(), lastKept = 0, every = 10000;
  function tell(words) {
    savedWords = words;
    var spot = form.querySelector(".step-saved");
    if (spot) spot.textContent = words;
  }
  function keep(leaving) {
    clearTimeout(waiting);
    waiting = null;
    lastKept = Date.now();
    var body = typed();
    body.delete("_return");
    var post = function () {
      return fetch(saveURL, {method: "POST", credentials: "include", body: body, keepalive: !!leaving}).then(async function (response) {
        if (!response.ok) throw new Error();
        var next = await response.json();
        [["step_token", next.step_token], ["module_csrf", next.csrf]].forEach(function (pair) {
          var field = form.querySelector("input[name=" + pair[0] + "]");
          if (field && pair[1]) field.value = pair[1];
        });
        tell("Saved at " + new Date().toLocaleTimeString([], {hour: "numeric", minute: "2-digit"}));
      }).catch(function () { tell("Not saved yet. We'll try again."); soon(); });
    };
    if (leaving) { post(); return; }
    pending = pending.then(post);
  }
  function soon() {
    if (!saveURL || waiting) return;
    waiting = setTimeout(function () { if (!busy) keep(); else waiting = null; }, Math.max(1500, lastKept + every - Date.now()));
  }
  document.addEventListener("visibilitychange", function () {
    if (document.visibilityState === "hidden" && waiting && !busy) keep(true);
  });

  // Sends every answer so far. The answer is the page as it now stands, so questions that
  // depend on this section are right in the next one.
  async function save(id) {
    clearTimeout(waiting);
    waiting = null;
    await pending;
    var body = typed();
    body.append("screen", id);
    var response = await fetch(saveURL, {method: "POST", credentials: "include", body: body});
    var page = new DOMParser().parseFromString(await response.text(), "text/html");
    var fresh = page.querySelector("form[data-steps]");
    if (!fresh) {
      if (response.status === 429) throw new Error("We're getting a lot of requests from your connection. Please wait a minute and try again. Nothing you typed is lost.");
      var said = page.querySelector(".problem");
      throw new Error(said && said.textContent.trim() || "Your answers could not be saved. Check your connection and try again.");
    }
    var open = form.querySelector(".step-list").open;
    form.replaceChildren.apply(form, Array.prototype.slice.call(fresh.childNodes).map(function (n) { return document.importNode(n, true); }));
    ready();
    if (response.ok) savedWords = "Saved at " + new Date().toLocaleTimeString([], {hour: "numeric", minute: "2-digit"});
    lastKept = Date.now();
    show(id);
    form.querySelector(".step-list").open = open;
    return response.ok;
  }

  function ready() {
    tickBoxes();
    ask();
    if (!single) review();
  }

  form.addEventListener("click", async function (event) {
    var part = event.target.closest("[data-part]");
    if (part) { event.preventDefault(); go(part.getAttribute("data-part")); return; }
    var button = event.target.closest("[data-go]");
    if (!button || busy) return;
    var all = sections();
    var at = all.findIndex(function (s) { return !s.hidden; });
    var id = idOf(all[at]);
    if (button.getAttribute("data-go") === "back") { go(idOf(all[at - 1])); return; }
    if (!saveURL) { go(idOf(all[at + 1])); return; }
    busy = true;
    button.disabled = true;
    try {
      if (await save(id)) {
        all = sections();
        at = all.findIndex(function (s) { return idOf(s) === id; });
        go(idOf(all[Math.min(at + 1, all.length - 1)]));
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

  // Follow-ups appear while the answer is typed. If they waited for the box to be left, the
  // button would move away from under the press that left it.
  form.addEventListener("input", function () { ask(); soon(); });
  form.addEventListener("change", function () {
    ask();
    soon();
    if (single) return;
    var at = sections().findIndex(function (s) { return !s.hidden; });
    if (at >= 0) show(idOf(sections()[at]));
  });
  // A new entry in a list has follow-ups of its own.
  form.addEventListener("click", function (event) { if (event.target.closest(".tv-repeat-add, .tv-repeat-remove")) setTimeout(function () { ask(); soon(); }); });
  form.addEventListener("submit", function () { clearTimeout(waiting); waiting = null; });

  ready();
  if (single) return;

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

  // Someone coming back starts where they stopped.
  var bad = missed();
  show(bad ? idOf(bad) : wanted() || form.getAttribute("data-at"));
})();
