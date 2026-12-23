// The bases page: picking a node in a base's row puts the command that
// attaches that base into the resource's command box, the Copy button copies
// it, and the filter hides resources whose name does not match.
(function () {
  "use strict";
  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll(".resbases").forEach(function (sec) {
      var input = sec.querySelector(".cmd input");
      if (!input) return;
      function select(btn) {
        sec.querySelectorAll(".node.selected").forEach(function (b) { b.classList.remove("selected"); });
        btn.classList.add("selected");
        input.value = btn.getAttribute("data-cmd");
      }
      var first = Array.prototype.find.call(sec.querySelectorAll(".node"), function (b) {
        return b.getAttribute("data-cmd") === input.value;
      });
      if (first) first.classList.add("selected");
      sec.addEventListener("click", function (e) {
        var node = e.target.closest(".node");
        if (node) { select(node); return; }
        var copy = e.target.closest("[data-copy]");
        if (!copy) return;
        input.select();
        var done = function () {
          copy.textContent = "Copied";
          setTimeout(function () { copy.textContent = "Copy"; }, 1500);
        };
        if (navigator.clipboard && window.isSecureContext) {
          navigator.clipboard.writeText(input.value).then(done, function () { document.execCommand("copy"); done(); });
        } else {
          document.execCommand("copy");
          done();
        }
      });
      input.addEventListener("focus", function () { input.select(); });
    });
    document.querySelectorAll("[data-filter]").forEach(function (f) {
      var sel = f.getAttribute("data-filter");
      f.addEventListener("input", function () {
        var q = f.value.trim().toLowerCase();
        document.querySelectorAll(sel).forEach(function (el) {
          el.hidden = q !== "" && (el.getAttribute("data-name") || "").toLowerCase().indexOf(q) < 0;
        });
      });
    });
  });
})();
