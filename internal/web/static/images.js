// SPDX-License-Identifier: Apache-2.0
// Uploaded images: a Pause/Play button for each animated GIF, and the alt text
// in place of an image that cannot be loaded.
//
// Without this script an animated GIF still starts as its first frame for a
// reader who asked for reduced motion (its <picture>), and a browser shows a
// broken image's alt text its own way.
(function () {
  "use strict";
  var main = document.querySelector("main");
  if (!main) return;

  // Waits between tries for a still. The server cuts only a few at a time and
  // answers 503 to a request that waited too long, which a page with several
  // GIFs can run into.
  var RETRY_MS = [1000, 3000, 5000, 10000];
  var reduced = window.matchMedia ? window.matchMedia("(prefers-reduced-motion: reduce)") : { matches: false };

  // contentURL is an image's file, or its first frame. It is put together here,
  // from the ID in the image's src, so that no text of the page becomes a URL.
  function contentURL(img, still) {
    var id = (img.getAttribute("src") || "").split("?")[0].split("/")[4] || "";
    return "/api/v1/images/" + encodeURIComponent(id) + "/content" + (still ? "?still=true" : "");
  }

  // Loads run one at a time, so a page never asks for more stills at once than
  // the server cuts for one user. One that failed goes to the back of the line
  // after a wait, so it holds up no other.
  var queue = [];
  var busy = false;

  function enqueue(job) {
    queue.push(job);
    pump();
  }

  function pump() {
    if (busy || !queue.length) return;
    busy = true;
    var job = queue.shift();
    if (!job.wanted()) return next();
    var probe = new Image();
    probe.onload = function () {
      if (job.wanted()) job.show();
      next();
    };
    probe.onerror = function () {
      if (job.wanted()) {
        if (job.tries < RETRY_MS.length) {
          setTimeout(function () { enqueue(job); }, RETRY_MS[job.tries++]);
        } else {
          job.fail();
        }
      }
      next();
    };
    probe.src = job.url;
  }

  function next() {
    busy = false;
    pump();
  }

  // picture drops the <source> that chose the still, once the script takes
  // over, so that src says what is shown.
  function takeOver(img) {
    var parent = img.parentNode;
    if (parent && parent.tagName === "PICTURE") {
      var source = parent.querySelector("source");
      if (source) source.remove();
    }
  }

  function showingStill(img) {
    var state = img.qz;
    if (state.chosen !== null) return state.chosen;
    return reduced.matches;
  }

  function label(img) {
    var button = img.qz.button;
    var word = showingStill(img) ? "Play" : "Pause";
    button.textContent = word;
    button.setAttribute("aria-label", word + " animation: " + img.alt);
  }

  // setStill switches an animated GIF between its file and its first frame.
  function setStill(img, still) {
    var state = img.qz;
    state.chosen = still;
    var mine = ++state.turn;
    label(img);
    var url = contentURL(img, still);
    enqueue({
      url: url,
      tries: 0,
      wanted: function () { return state.turn === mine && img.isConnected; },
      show: function () {
        takeOver(img);
        img.setAttribute("src", url);
      },
      fail: function () { missing(img); }
    });
  }

  // missing puts the alt text where an image could not be loaded.
  function missing(img) {
    if (!img.isConnected) return;
    var text = document.createElement("span");
    text.className = "image-missing";
    text.textContent = img.alt;
    if (img.title) text.title = img.title;
    text.qzSrc = img.qzSrc;
    var box = boxOf(img);
    if (img.qz && img.qz.button) img.qz.button.remove();
    box.replaceWith(text);
  }

  // boxOf is what an image takes up on the page.
  function boxOf(img) {
    var parent = img.parentNode;
    return parent && parent.tagName === "PICTURE" ? parent : img;
  }

  function failed(img) {
    var state = img.qz;
    var still = img.getAttribute("data-still");
    // A still that failed may only have found the server busy.
    if (state && still && showingStill(img)) {
      if (!state.retrying) {
        state.retrying = true;
        setStill(img, true);
      }
      return;
    }
    missing(img);
  }

  function setUp(img) {
    if (img.qz) return;
    img.qz = { chosen: null, turn: 0, button: null, retrying: false };
    // What the server wrote, to know the image again in a new preview.
    img.qzSrc = img.getAttribute("src");
    if (img.getAttribute("data-still")) {
      var button = document.createElement("button");
      button.type = "button";
      button.className = "gif-toggle";
      img.qz.button = button;
      button.addEventListener("click", function (e) {
        e.preventDefault();
        setStill(img, !showingStill(img));
      });
      // A button may not be inside a link.
      var box = img.closest("a") || img.closest("picture") || img;
      box.after(button);
      label(img);
    }
    // It may have failed before this script ran.
    if (img.complete && img.naturalWidth === 0) failed(img);
  }

  function setUpAll() {
    main.querySelectorAll("img.qz-image").forEach(setUp);
  }

  // swapPreview shows the HTML of a new preview in target, keeping the images
  // that are already there: a paused GIF stays paused, and one that could not be
  // loaded is not asked for again.
  window.quizzoticSwapPreview = function (target, html) {
    var next = document.createElement("template");
    next.innerHTML = html; // nothing in a template is fetched
    var old = new Map(); // src -> images, or their alt texts, in page order
    target.querySelectorAll("img.qz-image, span.image-missing").forEach(function (el) {
      if (!el.qzSrc) return;
      if (!old.has(el.qzSrc)) old.set(el.qzSrc, []);
      old.get(el.qzSrc).push(el);
    });
    var moves = [];
    next.content.querySelectorAll("img.qz-image").forEach(function (img) {
      var same = old.get(img.getAttribute("src"));
      if (!same || !same.length) return;
      var mark = document.createElement("span");
      moves.push({ mark: mark, kept: same.shift(), alt: img.getAttribute("alt"), title: img.getAttribute("title") });
      boxOf(img).replaceWith(mark);
    });
    target.replaceChildren(next.content);
    moves.forEach(function (move) {
      var kept = move.kept;
      if (move.title === null) kept.removeAttribute("title");
      else kept.setAttribute("title", move.title);
      if (kept.tagName !== "IMG") {
        kept.textContent = move.alt;
        move.mark.replaceWith(kept);
        return;
      }
      kept.setAttribute("alt", move.alt);
      var box = boxOf(kept);
      move.mark.replaceWith(box);
      var button = kept.qz.button;
      if (button) {
        (kept.closest("a") || box).after(button);
        label(kept);
      }
    });
  };

  // Errors do not bubble, so listen on the way down.
  main.addEventListener("error", function (e) {
    var img = e.target;
    if (img.tagName !== "IMG" || !img.classList.contains("qz-image")) return;
    setUp(img);
    if (img.isConnected) failed(img);
  }, true);

  // The reader's setting can change while the page is open.
  if (reduced.addEventListener) {
    reduced.addEventListener("change", function () {
      main.querySelectorAll("img.qz-image[data-still]").forEach(function (img) {
        if (img.qz && img.qz.chosen === null) label(img);
      });
    });
  }

  // The problem editor swaps in a new preview as you type.
  if (window.MutationObserver) {
    new MutationObserver(setUpAll).observe(main, { childList: true, subtree: true });
  }
  setUpAll();
})();
