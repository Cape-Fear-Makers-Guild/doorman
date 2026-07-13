// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Progressive-enhancement column sorting for tables marked class="sortable".
// No dependency (matches the vendored-htmx, possibly air-gapped philosophy):
// templ renders every row server-side; this only reorders the rows already in
// the DOM when a header is clicked. Delegating from document keeps it working
// after htmx swaps a <tbody> (e.g. the members live search) without re-binding.
(function () {
  "use strict";

  // sortKey returns the value a cell sorts on: its explicit data-sort override
  // if present, otherwise its trimmed text (badge/link markup collapses to text).
  function sortKey(row, idx) {
    var cell = row.children[idx];
    if (!cell) return "";
    var explicit = cell.getAttribute("data-sort");
    return explicit !== null ? explicit : cell.textContent.trim();
  }

  // comparer sorts numerically when both cells parse as numbers (counts, error
  // totals), else with a numeric-aware, case-insensitive text compare (names,
  // emails, and ISO-ish timestamps all sort correctly this way).
  function comparer(idx, asc) {
    return function (a, b) {
      var v1 = sortKey(a, idx);
      var v2 = sortKey(b, idx);
      var n1 = parseFloat(v1);
      var n2 = parseFloat(v2);
      var bothNumeric = v1 !== "" && v2 !== "" && !isNaN(n1) && !isNaN(n2);
      var cmp = bothNumeric
        ? n1 - n2
        : v1.localeCompare(v2, undefined, { numeric: true, sensitivity: "base" });
      return asc ? cmp : -cmp;
    };
  }

  function sortByHeader(table, th) {
    var body = table.tBodies[0];
    if (!body) return;
    var headerRow = th.parentNode;
    var idx = Array.prototype.indexOf.call(headerRow.children, th);
    if (idx < 0) return;

    // Toggle: ascending unless this column is already ascending.
    var asc = th.getAttribute("aria-sort") !== "ascending";
    Array.prototype.forEach.call(headerRow.children, function (c) {
      c.removeAttribute("aria-sort");
    });
    th.setAttribute("aria-sort", asc ? "ascending" : "descending");

    // Skip the empty-state placeholder row (only present with zero data rows).
    var rows = Array.prototype.filter.call(body.rows, function (r) {
      return !r.querySelector("td.empty");
    });
    rows.sort(comparer(idx, asc));
    rows.forEach(function (r) {
      body.appendChild(r);
    });
  }

  document.addEventListener("click", function (e) {
    var target = e.target;
    if (!target || !target.closest) return;
    var th = target.closest("th");
    if (!th) return;
    var table = th.closest("table.sortable");
    if (!table) return;
    sortByHeader(table, th);
  });
})();
