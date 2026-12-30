// SPDX-License-Identifier: Apache-2.0
// Adding images in the problem editor: file picker, paste and drop. Each file
// is uploaded, then waits for its alt text before ![alt](image:<id>) goes into
// its text box at the cursor. The file's name is never used. Nothing here
// changes what was typed, whether an upload is cancelled or fails.
(function () {
  "use strict";
  var form = document.getElementById("problem-form");
  if (!form || !form.hasAttribute("data-image-max") || !window.FormData || !window.XMLHttpRequest) return;
  var uploadURL = "/api/v1/images";
  var maxBytes = Number(form.getAttribute("data-image-max"));
  // An upload is given up only when it stops moving, so a slow one is left
  // alone. While the file is being sent, the server may keep it waiting 30
  // seconds for its turn before reading it. Once the browser has sent the last
  // byte, much of the file may still be on its way through a slow link, and the
  // server then has to check and store it.
  var STALL_MS = 90000;
  var REPLY_MS = 180000;

  var fields = []; // {box, area, list, used}
  form.querySelectorAll(".image-upload").forEach(function (box) {
    var area = form.elements.namedItem(box.getAttribute("data-for"));
    if (!area) return;
    var name = box.getAttribute("data-for").replace("_", " ");
    var field = { box: box, area: area, name: name, list: box.querySelector(".image-queue"), used: false, edits: 0 };
    fields.push(field);
    box.hidden = false;
    // A text box nobody has been in has its cursor at the start.
    area.addEventListener("focus", function () { field.used = true; });
    area.addEventListener("input", function () {
      field.edits++;
      field.used = true;
    });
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

  // takesText says whether dropped text or a dropped link lands in target.
  function takesText(target) {
    return !!target && (target.tagName === "TEXTAREA" ||
      (target.tagName === "INPUT" && /^(text|search|url|email)$/.test(target.type)));
  }

  // Nothing dropped anywhere on the page may make the browser open it in place
  // of the editor and lose the typed text. A file is taken only by a text box
  // that has images, or its upload control. Text and links go into any text
  // box, as they always did, and nowhere else.
  document.addEventListener("dragover", function (e) {
    var files = hasFiles(e);
    if (!files && takesText(e.target)) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = files && fieldAt(e.target) ? "copy" : "none";
  });
  document.addEventListener("drop", function (e) {
    var files = hasFiles(e);
    if (!files && takesText(e.target)) return;
    e.preventDefault();
    var field = files && fieldAt(e.target);
    if (field) add(field, Array.prototype.slice.call(e.dataTransfer.files));
  });

  // Screen readers hear what is added to these two, which are on the page from
  // the start: the alt text prompt and errors, not the progress of an upload.
  var polite = liveRegion("status");
  var urgent = liveRegion("alert");

  function liveRegion(role) {
    var region = document.createElement("div");
    region.className = "sr-only";
    region.setAttribute("role", role);
    region.setAttribute("aria-atomic", "false");
    form.appendChild(region);
    return region;
  }

  function announce(region, text) {
    var line = document.createElement("p");
    line.textContent = text;
    region.appendChild(line);
    setTimeout(function () { line.remove(); }, 10000);
  }

  // Uploads run one at a time.
  var waiting = [];
  var uploading = false;

  function add(field, files) {
    files.forEach(function (file) {
      var item = document.createElement("li");
      item.className = "image-item";
      field.list.appendChild(item);
      var entry = { field: field, file: file, item: item, edits: field.edits, abort: null };
      if (maxBytes && file.size > maxBytes) {
        fail(entry, message(413), false);
        return;
      }
      queue(entry);
    });
  }

  function queue(entry) {
    show(entry, [status("Waiting to upload…"), cancelButton(entry)]);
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

  // show replaces what an image's item holds. Focus that was inside it, as on
  // "Try again", stays on the item and does not fall back to the page.
  function show(entry, nodes) {
    var item = entry.item;
    var focused = item.contains(document.activeElement);
    item.replaceChildren.apply(item, nodes);
    if (focused) hold(item);
  }

  // hold focuses an item itself, where a second press of Enter does nothing.
  function hold(item) {
    item.tabIndex = -1;
    item.focus();
  }

  function status(text) {
    var p = document.createElement("p");
    p.className = "image-status";
    p.textContent = text;
    return p;
  }

  function button(text, onClick) {
    var b = document.createElement("button");
    b.type = "button";
    b.textContent = text;
    b.addEventListener("click", onClick);
    return b;
  }

  // cancelButton gives up an upload that is waiting or running. The file may
  // have reached the server already; an image nothing uses is collected there.
  function cancelButton(entry) {
    return button("Cancel", function () {
      var at = waiting.indexOf(entry);
      if (at >= 0) waiting.splice(at, 1);
      remove(entry);
      if (entry.abort) entry.abort();
    });
  }

  function remove(entry) {
    var field = entry.field;
    var used = field.used;
    entry.item.remove();
    field.area.focus();
    // Going back to a box nobody has been in does not move where images go.
    field.used = used;
  }

  function fail(entry, text, retry) {
    var p = status(text);
    p.className = "image-status error";
    var nodes = [p];
    if (retry) nodes.push(button("Try again", function () { queue(entry); }));
    nodes.push(button("Dismiss", function () { remove(entry); }));
    show(entry, nodes);
    announce(urgent, text);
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
    var p = status("Uploading…");
    var bar = document.createElement("progress");
    bar.max = 100;
    bar.setAttribute("aria-label", "Upload progress");
    show(entry, [p, bar, cancelButton(entry)]);
    var xhr = new XMLHttpRequest();
    var timer = null;
    var sent = 0;
    var allSent = false;
    var over = false;

    // finish ends this upload once, however it ended.
    function finish() {
      over = true;
      clearTimeout(timer);
      entry.abort = null;
    }
    function giveUpAfter(ms) {
      clearTimeout(timer);
      timer = setTimeout(function () {
        finish();
        xhr.abort();
        fail(entry, "The upload stopped responding. Check your connection and try again.", true);
        done();
      }, ms);
    }
    entry.abort = function () {
      finish();
      xhr.abort();
      done();
    };

    xhr.open("POST", uploadURL);
    xhr.setRequestHeader("X-CSRF-Token", form.elements.namedItem("csrf_token").value);
    // Always the raw form; the server reads the type from the bytes.
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    xhr.upload.addEventListener("progress", function (e) {
      if (over || allSent || e.loaded <= sent) return;
      sent = e.loaded;
      giveUpAfter(STALL_MS);
      if (!e.lengthComputable) return;
      bar.value = Math.round((100 * e.loaded) / e.total);
      p.textContent = "Uploading… " + bar.value + "%";
    });
    xhr.upload.addEventListener("load", function () {
      if (over) return;
      allSent = true;
      giveUpAfter(REPLY_MS);
    });
    xhr.addEventListener("loadend", function () {
      if (over) return;
      finish();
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
    giveUpAfter(STALL_MS);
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
        announce(urgent, "Write alt text for the image before inserting it.");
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

    show(entry, [thumb, label, help, insert, button("Cancel", function () { remove(entry); })]);
    announce(polite, "Image uploaded for the " + entry.field.name +
      ". Write its alt text, then choose Insert image.");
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
    var text = "Insert or cancel this image before saving.";
    if (!item.querySelector(".image-pending")) {
      var note = document.createElement("p");
      note.className = "image-pending error";
      note.textContent = text;
      item.appendChild(note);
    }
    announce(urgent, text);
    var alt = item.querySelector("input");
    if (alt) alt.focus();
    else hold(item);
    item.scrollIntoView({ block: "center" });
  });
})();
