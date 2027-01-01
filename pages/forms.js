// Questionnaire controls use the public forms kit's typed fields and offline queue.
(function () {
  function addDeleteButton(input) {
    var field = input.closest(".tv-field");
    var form = input.closest("form[data-upload]");
    if (!field || !form || field.querySelector(".intake-delete-upload")) return;
    var button = document.createElement("button");
    button.type = "button";
    button.className = "intake-delete-upload";
    button.textContent = "Delete document";
    field.appendChild(button);
    button.addEventListener("click", async function () {
      var status = document.getElementById("questionnaire-save-status");
      button.disabled = true;
      try {
        await form.intakeSave;
        await form.intakeUpload;
        var response = await fetch(input.getAttribute("data-delete-upload"), {method: "DELETE", credentials: "include", headers: {"X-Togavsu-Context-Token": form.elements.context.value, "X-CSRF-Token": form.elements.csrf.value}});
        if (!response.ok) throw new Error("The document could not be deleted. Try again when you're online.");
        var name = field.querySelector(".tv-file-name");
        if (name) name.remove();
        var ref = field.querySelector('input[name="' + CSS.escape(input.getAttribute("data-field-file") + ".__ref") + '"]');
        if (ref) ref.remove();
        input.value = "";
        input.removeAttribute("data-delete-upload");
        button.remove();
        if (status) status.textContent = "Document deleted.";
      } catch (error) {
        button.disabled = false;
        if (status) status.textContent = error.message;
      }
    });
  }
  document.querySelectorAll("input[data-delete-upload]").forEach(addDeleteButton);

  // A context token lasts five minutes and a large file takes longer, so a long upload
  // asks the page around this frame for a fresh one as it goes.
  function freshToken(form) {
    if (window.parent === window) return Promise.resolve();
    return new Promise(function (resolve) {
      var coreOrigin = new URL(document.baseURI).origin;
      var id = "upload-" + Math.random().toString(36).slice(2);
      var timer = setTimeout(done, 5000);
      function done() { clearTimeout(timer); window.removeEventListener("message", heard); resolve(); }
      function heard(event) {
        if (event.source !== window.parent || event.origin !== coreOrigin || !event.data || event.data.request_id !== id) return;
        if (event.data.type === "togavsu:context.token" && event.data.token) form.elements.context.value = event.data.token;
        done();
      }
      window.addEventListener("message", heard);
      window.parent.postMessage({type: "togavsu:context.refresh", request_id: id}, coreOrigin);
    });
  }

  // The file goes in parts, and every step is tried again twice, so its size is limited
  // only by the firm's settings and one dropped connection doesn't lose it.
  async function sendFile(form, question, file, status) {
    var base = form.getAttribute("data-upload") + "/parts";
    var failed = "The document could not be uploaded. Choose it again.";
    async function post(url, type, body) {
      for (var tries = 1; ; tries++) {
        try { return await postOnce(url, type, body); }
        catch (error) { if (error.final || tries === 3) throw error; }
        await new Promise(function (resolve) { setTimeout(resolve, tries * 1000); });
      }
    }
    async function postOnce(url, type, body) {
      var headers = {"X-Togavsu-Context-Token": form.elements.context.value, "X-CSRF-Token": form.elements.csrf.value, "Content-Type": type};
      var response = await fetch(url, {method: "POST", credentials: "include", headers: headers, body: body}).catch(function () { throw new Error(failed); });
      var result = await response.json().catch(function () { if (response.ok) throw new Error(failed); return {}; });
      if (!response.ok) { var error = new Error(result.message || failed); error.final = response.status >= 400 && response.status < 500; throw error; }
      return result;
    }
    var refreshed = Date.now();
    await freshToken(form);
    var upload = await post(base, "application/json", JSON.stringify({question_id: question, file_name: file.name, size_bytes: file.size}));
    for (var offset = 0; offset < file.size;) {
      if (Date.now() - refreshed > 120000) { refreshed = Date.now(); await freshToken(form); }
      offset = (await post(base + "/" + encodeURIComponent(upload.upload_id) + "?offset=" + offset, "application/octet-stream", file.slice(offset, offset + upload.part_size_bytes))).next_offset;
      if (status) status.textContent = "Uploading document: " + Math.floor(offset * 100 / file.size) + "%.";
    }
    await freshToken(form);
    return post(base + "/" + encodeURIComponent(upload.upload_id) + "/finish", "application/json", "{}");
  }

  document.addEventListener("change", function (event) {
    var input = event.target;
    if (!input.matches || !input.matches("input[type=file][data-field-file]")) return;
    var form = input.closest("form[data-upload]");
    if (!form || !input.files.length) return;
    var status = document.getElementById("questionnaire-save-status");
    var field = input.closest(".tv-field");
    var name = input.getAttribute("data-field-file");
    var file = input.files[0];
    if (status) status.textContent = "Uploading document.";
    form.intakeUpload = (form.intakeUpload || Promise.resolve()).then(async function () {
      try {
        await form.intakeSave;
        var result = await sendFile(form, name, file, status);
        var ref = field.querySelector('input[name="' + CSS.escape(name + ".__ref") + '"]');
        if (!ref) {
          ref = document.createElement("input");
          ref.type = "hidden";
          ref.name = name + ".__ref";
          field.appendChild(ref);
        }
        ref.value = result.file_id;
        input.setAttribute("data-delete-upload", form.getAttribute("data-upload") + "/" + result.id);
        addDeleteButton(input);
        var label = field.querySelector(".tv-file-name");
        if (!label) { label = document.createElement("p"); label.className = "tv-file-name"; field.appendChild(label); }
        label.textContent = file.name;
        form.intakeUploadFailed = false;
        if (status) status.textContent = "Document uploaded.";
      } catch (error) {
        form.intakeUploadFailed = true;
        if (status) status.textContent = error.message || "The document could not be uploaded. Choose it again when you're online.";
      }
    });
  });

  // Conditions are evaluated by the kit on the server. After a controlling
  // answer has saved, refresh the sections to show the matching questions.
  document.addEventListener("change", function (event) {
    var input = event.target;
    var form = input.closest && input.closest("form[data-condition-fields]");
    if (!form || !input.name || navigator.onLine === false) return;
    var keys = JSON.parse(form.getAttribute("data-condition-fields") || "[]") || [];
    if (keys.indexOf(input.name) === -1) return;
    var pending = form.intakeSave;
    if (!pending) return;
    pending.then(function (saved) {
      if (saved && pending === form.intakeSave && !form.intakeSubmitting) window.location.reload();
    });
  });

  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form.matches("form[data-upload]")) return;
    event.preventDefault();
    if (form.intakeSubmitting) return;
    form.intakeSubmitting = true;
    Promise.resolve(form.intakeUpload).then(function () { return form.intakeSave; }).then(function () {
      if (form.intakeUploadFailed || navigator.onLine === false) {
        form.intakeSubmitting = false;
        var status = document.getElementById("questionnaire-save-status");
        if (status) status.textContent = "Your answers can stay saved offline. Connect to the internet and finish any document upload before submitting.";
        return;
      }
      // Native submit uses the full-submit action. Autosave keeps its own URL.
      HTMLFormElement.prototype.submit.call(form);
    });
  });
})();
