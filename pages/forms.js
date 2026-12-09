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

  document.addEventListener("change", function (event) {
    var input = event.target;
    if (!input.matches || !input.matches("input[type=file][data-field-file]")) return;
    var form = input.closest("form[data-upload]");
    if (!form || !input.files.length) return;
    var status = document.getElementById("questionnaire-save-status");
    var field = input.closest(".tv-field");
    var name = input.getAttribute("data-field-file");
    var file = input.files[0];
    var body = new FormData();
    body.append("file", file);
    body.append("question_id", name);
    body.append("context", form.elements.context.value);
    body.append("csrf", form.elements.csrf.value);
    if (status) status.textContent = "Uploading document.";
    form.intakeUpload = (form.intakeUpload || Promise.resolve()).then(async function () {
      try {
        await form.intakeSave;
        var response = await fetch(form.getAttribute("data-upload"), {method: "POST", credentials: "include", headers: {"X-CSRF-Token": form.elements.csrf.value}, body: body});
        var result = await response.json();
        if (!response.ok) throw new Error(result.message || "The document could not be uploaded. Choose it again.");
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
