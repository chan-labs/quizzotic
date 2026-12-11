// SPDX-License-Identifier: Apache-2.0
// A code block is a tab stop only so it can be scrolled from the keyboard, so
// this drops the stop from blocks with nothing to scroll, and restores it when
// a resize makes one overflow. Without it, every block keeps its tab stop.
(function () {
  "use strict";
  var main = document.querySelector("main");
  if (!main || !window.ResizeObserver || !window.MutationObserver) return;

  function update(pre) {
    if (pre.scrollWidth > pre.clientWidth) {
      pre.setAttribute("tabindex", "0");
    } else if (pre !== document.activeElement) {
      // Never pull focus out from under the reader.
      pre.removeAttribute("tabindex");
    }
  }

  // Fires once on observe, then whenever a block's size changes, including
  // when a hidden one is first shown.
  var sizes = new ResizeObserver(function (entries) {
    entries.forEach(function (e) { update(e.target); });
  });

  function watch() {
    sizes.disconnect(); // let go of blocks that have been replaced
    main.querySelectorAll("pre").forEach(function (pre) { sizes.observe(pre); });
  }

  // The problem editor swaps in a new preview as you type.
  new MutationObserver(watch).observe(main, { childList: true, subtree: true });
  watch();

  // A late web font can change a line's width without changing the box.
  if (document.fonts) document.fonts.ready.then(watch);
})();
