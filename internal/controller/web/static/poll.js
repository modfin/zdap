// Polls the parts of a page that carry hx-get and hx-trigger="every Ns" and
// replaces their contents. It is the subset of htmx these pages use, so the
// real htmx can replace this file without template changes: like htmx, a
// response with status 286 is swapped in and ends the polling.
(function () {
  "use strict";
  function every(el) {
    var m = /^every\s+(\d+(?:\.\d+)?)(ms|s)$/.exec((el.getAttribute("hx-trigger") || "").trim());
    if (!m) return 0;
    return m[2] === "ms" ? +m[1] : +m[1] * 1000;
  }
  // An element with class "follow" stays scrolled to the bottom if it was at
  // the bottom before the swap, like a terminal following a log.
  function atBottom(el) { return el.scrollHeight - el.scrollTop - el.clientHeight < 8; }
  function start(el) {
    var ms = every(el), url = el.getAttribute("hx-get"), busy = false, timer;
    if (!ms || !url) return;
    var follow = el.classList.contains("follow");
    if (follow) el.scrollTop = el.scrollHeight;
    timer = setInterval(function () {
      if (busy || document.hidden) return;
      busy = true;
      fetch(url, { headers: { "HX-Request": "true" }, credentials: "same-origin" })
        .then(function (r) {
          if (!r.ok) return Promise.reject(r.status);
          return r.text().then(function (html) {
            var stick = follow && atBottom(el);
            el.innerHTML = html;
            if (window.zdapTimes) window.zdapTimes(el);
            if (window.zdapSort) window.zdapSort(el);
            if (stick) el.scrollTop = el.scrollHeight;
            el.classList.remove("poll-failed");
            if (r.status === 286) clearInterval(timer);
          });
        })
        .catch(function () { el.classList.add("poll-failed"); })
        .finally(function () { busy = false; });
    }, ms);
  }
  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll("[hx-get][hx-trigger]").forEach(start);
  });
})();
