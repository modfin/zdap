// Times are rendered in UTC, as <time datetime="..."> elements. The header's
// toggle shows them in the browser's time zone instead, and the choice is
// kept in localStorage for every page. poll.js calls zdapTimes on what it
// swaps in, so refreshed parts follow the choice too.
(function () {
  "use strict";
  var KEY = "zdap-times";
  var zone = (Intl.DateTimeFormat().resolvedOptions().timeZone) || "local";
  function local() {
    try { return localStorage.getItem(KEY) === "local"; } catch (e) { return false; }
  }
  function pad(n) { return n < 10 ? "0" + n : "" + n; }
  function fmt(d, utc, clock) {
    var y = utc ? d.getUTCFullYear() : d.getFullYear(), mo = utc ? d.getUTCMonth() : d.getMonth(),
        da = utc ? d.getUTCDate() : d.getDate(), h = utc ? d.getUTCHours() : d.getHours(),
        mi = utc ? d.getUTCMinutes() : d.getMinutes(), s = utc ? d.getUTCSeconds() : d.getSeconds();
    var t = pad(h) + ":" + pad(mi) + ":" + pad(s);
    return clock ? t : y + "-" + pad(mo + 1) + "-" + pad(da) + " " + t;
  }
  function render(root) {
    var loc = local();
    (root || document).querySelectorAll("time[datetime]").forEach(function (el) {
      var d = new Date(el.getAttribute("datetime"));
      if (isNaN(d)) return;
      var clock = el.getAttribute("data-fmt") === "clock";
      el.textContent = fmt(d, !loc, clock);
      el.title = fmt(d, true, false) + " UTC · " + fmt(d, false, false) + " " + zone;
    });
    document.querySelectorAll("[data-tz-toggle]").forEach(function (b) {
      b.textContent = loc ? zone : "UTC";
      b.classList.toggle("local", loc);
    });
  }
  window.zdapTimes = render;
  document.addEventListener("DOMContentLoaded", function () {
    render(document);
    document.querySelectorAll("[data-tz-toggle]").forEach(function (b) {
      b.addEventListener("click", function () {
        try { localStorage.setItem(KEY, local() ? "utc" : "local"); } catch (e) {}
        render(document);
      });
    });
  });
})();
