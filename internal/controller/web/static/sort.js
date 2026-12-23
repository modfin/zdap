// Sortable tables: <table data-sortable="key"> with <th data-sort="text|num">.
// A cell sorts by its data-v when it has one, else by its text; an empty
// data-v (no value, such as no base yet) sorts last either way. Clicking a
// header sorts by it, clicking again reverses. The choice is remembered per
// table in localStorage and applied again when poll.js swaps the table in.
// With no choice, data-sort-default names the column (0-based) to sort by
// ascending, which should be the order the server renders.
(function () {
  "use strict";
  var KEY = "zdap-sort:";

  function load(name) {
    try { return JSON.parse(localStorage.getItem(KEY + name)); } catch (e) { return null; }
  }
  function save(name, s) {
    try { localStorage.setItem(KEY + name, JSON.stringify(s)); } catch (e) { /* private mode */ }
  }

  function value(td, type) {
    var v = td.hasAttribute("data-v") ? td.getAttribute("data-v") : td.textContent.trim();
    if (v === "") return null;
    return type === "num" ? parseFloat(v) : v;
  }
  function compare(a, b, type) {
    if (type === "num") return a - b;
    return String(a).localeCompare(String(b), undefined, { numeric: true, sensitivity: "base" });
  }

  function apply(table) {
    var name = table.getAttribute("data-sortable"), s = load(name);
    if (!s && table.hasAttribute("data-sort-default")) s = { col: +table.getAttribute("data-sort-default"), desc: false };
    var ths = table.querySelectorAll("thead th[data-sort]");
    ths.forEach(function (th) { th.removeAttribute("aria-sort"); });
    if (!s) return;
    var th = table.querySelector("thead th:nth-child(" + (s.col + 1) + ")");
    if (!th || !th.hasAttribute("data-sort")) return;
    var type = th.getAttribute("data-sort"), dir = s.desc ? -1 : 1;
    th.setAttribute("aria-sort", s.desc ? "descending" : "ascending");
    var body = table.tBodies[0];
    var rows = Array.prototype.filter.call(body.rows, function (r) { return r.cells.length > s.col; });
    if (rows.length < 2) return;
    rows.map(function (r, i) {
      return { r: r, i: i, v: value(r.cells[s.col], type), name: r.cells[0].textContent.trim() };
    }).sort(function (a, b) {
      if (a.v === null || b.v === null) {
        if (a.v !== b.v) return a.v === null ? 1 : -1;
      } else {
        var c = compare(a.v, b.v, type);
        if (c) return c * dir;
      }
      return compare(a.name, b.name, "text") || a.i - b.i;
    }).forEach(function (x) { body.appendChild(x.r); });
  }

  function init(root) {
    (root || document).querySelectorAll("table[data-sortable]").forEach(function (table) {
      table.querySelectorAll("thead th[data-sort]").forEach(function (th) {
        th.tabIndex = 0;
        th.title = "Sort by " + th.textContent.trim().toLowerCase();
      });
      apply(table);
    });
  }

  function click(th) {
    var table = th.closest("table[data-sortable]"), name = table.getAttribute("data-sortable");
    var col = Array.prototype.indexOf.call(th.parentNode.children, th), s = load(name);
    if (!s && table.hasAttribute("data-sort-default")) s = { col: +table.getAttribute("data-sort-default"), desc: false };
    save(name, { col: col, desc: !!(s && s.col === col && !s.desc) });
    apply(table);
  }
  document.addEventListener("click", function (e) {
    var th = e.target.closest && e.target.closest("table[data-sortable] thead th[data-sort]");
    if (th) click(th);
  });
  document.addEventListener("keydown", function (e) {
    var th = e.target.closest && e.target.closest("table[data-sortable] thead th[data-sort]");
    if (th && (e.key === "Enter" || e.key === " ")) { e.preventDefault(); click(th); }
  });

  window.zdapSort = init;
  document.addEventListener("DOMContentLoaded", function () { init(document); });
})();
