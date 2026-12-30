// SPDX-License-Identifier: Apache-2.0
// Adding images in the problem editor: file picker, paste and drop. Each file
// is uploaded, then waits for its alt text before ![alt](image:<id>) goes into
// its text box at the cursor. The file's name is never used.
(function () {
  "use strict";
  var form = document.getElementById("problem-form");
  if (!form || !form.getAttribute("data-image-url") || !window.FormData || !window.XMLHttpRequest) return;
  var uploadURL = form.getAttribute("data-image-url");
  var maxBytes = Number(form.getAttribute("data-image-max"));

  var fields = []; // {box, area, list, used}
  form.querySelectorAll(".image-upload").forEach(function (box) {
    var area = form.elements.namedItem(box.getAttribute("data-for"));
    if (!area) return;
    var field = { box: box, area: area, list: box.querySelector(".image-queue"), used: false, edits: 0 };
    fields.push(field);
    box.hidden = false;
    // A text box nobody has been in has its cursor at the start.
    area.addEventListener("focus", function () { field.used = true; });
    area.addEventListener("input", function () { field.edits++; });
    var input = box.querySelector('input[type="file"]');
    input.addEventListener("change", function () {
      add(field, Array.prototype.slice.call(input.files));
      input.value = "";
    });
    area.addEventListener("paste", function (e) {
      var files = pastedFiles(e.clipboardData);
      if (!files.length) return; // text pastes as it always did
      e.preventDefault();
      field.used = true;
      add(field, files);
    });
  });
  if (!fields.length) return;

  // Pasted files are taken only when there is no text, or the text is just
  // their names (as a file manager copies them).
  function pastedFiles(data) {
    if (!data || !data.files || !data.files.length) return [];
    var files = Array.prototype.slice.call(data.files);
    var text = data.getData("text/plain").trim();
    if (!text) return files;
    var names = text.split(/\r\n|\r|\n/).every(function (line) {
      return files.some(function (f) { return f.name && line.trim().slice(-f.name.length) === f.name; });
    });
    return names ? files : [];
  }

  function hasFiles(e) {
    return !!e.dataTransfer && Array.prototype.indexOf.call(e.dataTransfer.types, "Files") >= 0;
  }

  function fieldAt(target) {
    for (var i = 0; i < fields.length; i++) {
      var f = fields[i];
      if (target === f.area || f.box.contains(target)) return f;
    }
    return null;
  }

  // A file dropped anywhere on the form must not make the browser open it and
  // throw the typed text away.
  form.addEventListener("dragover", function (e) {
    if (!hasFiles(e)) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = fieldAt(e.target) ? "copy" : "none";
  });
  form.addEventListener("drop", function (e) {
    if (!hasFiles(e)) return;
    e.preventDefault();
    var field = fieldAt(e.target);
    if (field) add(field, Array.prototype.slice.call(e.dataTransfer.files));
  });

  // Uploads run one at a time.
  var waiting = [];
  var uploading = false;

  function add(field, files) {
    files.forEach(function (file) {
      var item = document.createElement("li");
      item.className = "image-item";
      field.list.appendChild(item);
      var entry = { field: field, file: file, item: item, edits: field.edits };
      if (maxBytes && file.size > maxBytes) {
        fail(entry, message(413), false);
        return;
      }
      queue(entry);
    });
  }

  function queue(entry) {
    status(entry, "Waiting to upload…");
    waiting.push(entry);
    pump();
  }

  function pump() {
    if (uploading || !waiting.length) return;
    uploading = true;
    upload(waiting.shift(), function () {
      uploading = false;
      pump();
    });
  }

  function status(entry, text) {
    var p = document.createElement("p");
    p.className = "image-status";
    p.setAttribute("role", "status");
    p.textContent = text;
    entry.item.replaceChildren(p);
    return p;
  }

  function button(text, onClick) {
    var b = document.createElement("button");
    b.type = "button";
    b.textContent = text;
    b.addEventListener("click", onClick);
    return b;
  }

  function remove(entry) {
    entry.item.remove();
    entry.field.area.focus();
  }

  function fail(entry, text, retry) {
    var p = status(entry, text);
    p.className = "image-status error";
    p.setAttribute("role", "alert");
    if (retry) entry.item.appendChild(button("Try again", function () { queue(entry); }));
    entry.item.appendChild(button("Dismiss", function () { remove(entry); }));
  }

  // message says why an upload failed.
  function message(code, detail) {
    switch (code) {
      case 413: return "That image is too large. The limit is " + size(maxBytes) + ".";
      case 415: return "That file is not a PNG, JPEG, WebP or GIF image.";
      case 422: return "That image cannot be used: " + (detail || "the file is damaged or too big in pixels") + ".";
      case 409: return "Your image storage is full. Deleting problems that have images frees space.";
      case 501: return "Image upload is not configured on this server.";
      case 503: return "Image storage is unavailable or busy. Try again shortly.";
      case 401:
      case 403: return "Your session has ended. Copy your text, then reload the page and sign in.";
      case 0: return "The upload did not reach the server. Check your connection and try again.";
      default: return "The upload failed (error " + code + ").";
    }
  }

  function size(n) {
    var mib = n / (1024 * 1024);
    if (mib >= 1) return Math.round(mib * 10) / 10 + " MiB";
    return Math.round(n / 1024) + " KiB";
  }

  function upload(entry, done) {
    var p = status(entry, "Uploading…");
    var bar = document.createElement("progress");
    bar.max = 100;
    bar.setAttribute("aria-label", "Upload progress");
    entry.item.appendChild(bar);
    var xhr = new XMLHttpRequest();
    xhr.open("POST", uploadURL);
    xhr.setRequestHeader("X-CSRF-Token", form.elements.namedItem("csrf_token").value);
    // Always the raw form; the server reads the type from the bytes.
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    xhr.upload.addEventListener("progress", function (e) {
      if (!e.lengthComputable) return;
      bar.value = Math.round((100 * e.loaded) / e.total);
      p.textContent = "Uploading… " + bar.value + "%";
    });
    xhr.addEventListener("loadend", function () {
      var body = null;
      try {
        body = JSON.parse(xhr.responseText);
      } catch (e) {
        body = null;
      }
      if ((xhr.status === 200 || xhr.status === 201) && body && body.id) {
        askAlt(entry, body.id);
      } else {
        fail(entry, message(xhr.status, body && body.detail), xhr.status === 0 || xhr.status >= 500);
      }
      done();
    });
    xhr.send(entry.file);
  }

  var count = 0;

  // askAlt shows the uploaded image and asks what is drawn on it.
  function askAlt(entry, id) {
    var n = ++count;
    var thumb = document.createElement("img");
    thumb.className = "image-thumb";
    thumb.alt = "The uploaded image";
    thumb.src = uploadURL + "/" + encodeURIComponent(id) + "/content";

    var label = document.createElement("label");
    label.textContent = "Alt text";
    var input = document.createElement("input");
    input.type = "text";
    input.className = "image-alt";
    label.appendChild(input);

    var help = document.createElement("p");
    help.className = "muted";
    help.id = "image-alt-help-" + n;
    help.textContent = "Describe what is drawn, not what it means: this text can be read before answering.";
    input.setAttribute("aria-describedby", help.id);

    var insert = button("Insert image", function () {
      var alt = input.value.replace(/\s+/g, " ").trim();
      if (!alt) {
        input.setAttribute("aria-invalid", "true");
        input.focus();
        return;
      }
      entry.item.remove();
      place(entry.field, "![" + escapeAlt(alt) + "](image:" + id + ")");
    });
    input.addEventListener("keydown", function (e) {
      // Enter inserts the image; it must not submit the problem.
      if (e.key !== "Enter") return;
      e.preventDefault();
      if (!e.isComposing && e.keyCode !== 229) insert.click();
    });

    entry.item.replaceChildren(thumb, label, help, insert, button("Cancel", function () { remove(entry); }));
    // Ask at once, without pulling the writer out of a box they are typing in:
    // only from nowhere in particular, or from the image's own box when
    // nothing was typed there meanwhile.
    var active = document.activeElement;
    var typing = active && (active.tagName === "TEXTAREA" || active.tagName === "INPUT") && active.type !== "file";
    if (!typing || (active === entry.field.area && entry.field.edits === entry.edits)) input.focus();
  }

  // escapeAlt keeps the typed text from being read as Markdown.
  function escapeAlt(text) {
    return text.replace(/[\\`*_[\]<&!~]/g, "\\$&");
  }

  // place puts markup at the cursor, after any selected text, so that nothing
  // typed is replaced.
  function place(field, markup) {
    var area = field.area;
    var at = field.used ? area.selectionEnd : area.value.length;
    if (!field.used && at > 0) markup = "\n\n" + markup;
    area.focus();
    area.setRangeText(markup, at, at, "end");
    field.used = true;
    area.dispatchEvent(new Event("input", { bubbles: true }));
  }

  // Saving now would leave out an image that is still on its way.
  form.addEventListener("submit", function (e) {
    // A failed upload does not count: its message says it was not added.
    var pending = form.querySelector(".image-item progress, .image-item .image-alt, .image-item .image-status:not(.error)");
    if (!pending) return;
    e.preventDefault();
    var item = pending.closest(".image-item");
    if (!item.querySelector(".image-pending")) {
      var note = document.createElement("p");
      note.className = "image-pending error";
      note.setAttribute("role", "alert");
      note.textContent = "Insert or cancel this image before saving.";
      item.appendChild(note);
    }
    var focus = item.querySelector("input, button");
    if (focus) focus.focus();
    item.scrollIntoView({ block: "center" });
  });
})();
