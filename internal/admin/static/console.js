// The admin console works without this script; each part below only makes a
// page easier to use, and does nothing when its elements are not there.
(function () {
  'use strict';
  var root = document.documentElement;
  root.classList.add('js');
  function all(sel, from) { return Array.prototype.slice.call((from || document).querySelectorAll(sel)); }
  function show(el, on) { if (el) el.hidden = !on; }
  // The browser skips autofocus on a field that was still hidden when it looked (Add NAS user's filter), so focus it here.
  all('[hidden][data-copy], [hidden][data-tab], [hidden][data-filter]').forEach(function (el) { el.hidden = false; if (el.autofocus) el.focus({ preventScroll: true }); });

  // The page under an open panel is out of reach, as it looks: Tab stays in the panel on top. A message over it can still be dismissed.
  for (var box = all('.scrim').pop(); box && box !== document.body; box = box.parentNode) {
    all(':scope > :not(.toast)', box.parentNode).forEach(function (el) { el.inert = el !== box; });
  }

  // Paging: 10 rows at a time, over the rows the search leaves.
  var size = 10;
  function page(table, to) {
    var pager = table.parentNode.querySelector('[data-pager]'), search = document.querySelector('[data-filter="' + table.id + '"]');
    var rows = all('[data-row]', table).filter(function (r) { return !r.dataset.out; });
    var last = Math.max(0, Math.ceil(rows.length / size) - 1);
    var p = Math.min(Math.max(to, 0), last);
    table.dataset.page = p;
    all('[data-row]', table).forEach(function (r) { r.hidden = true; });
    rows.slice(p * size, p * size + size).forEach(function (r) { r.hidden = false; });
    if (!pager) return;
    show(pager, true);
    pager.querySelector('[data-pagetext]').textContent = rows.length
      ? (p * size + 1) + ' to ' + Math.min(rows.length, (p + 1) * size) + ' of ' + rows.length
      // With nothing searched, only Buckets' space filter leaves a table empty.
      : search.value.trim() !== '' ? 'Nothing matches the search' : 'No buckets in this space';
    show(pager.querySelector('[data-prev]').parentNode, last > 0);
    pager.querySelector('[data-prev]').disabled = p === 0;
    pager.querySelector('[data-next]').disabled = p === last;
  }
  all('[data-pages]').forEach(function (table) {
    var pager = table.parentNode.querySelector('[data-pager]');
    page(table, 0);
    if (!pager) return;
    pager.querySelector('[data-prev]').addEventListener('click', function () { page(table, +table.dataset.page - 1); });
    pager.querySelector('[data-next]').addEventListener('click', function () { page(table, +table.dataset.page + 1); });
  });

  // Filter as you type: rows whose name does not match are left out. Activity's rows have none, and match by all their text.
  all('[data-filter]').forEach(function (input) {
    var target = document.getElementById(input.dataset.filter);
    if (!target) return;
    input.addEventListener('input', function () {
      var q = input.value.trim().toLowerCase();
      all('[data-row]', target).forEach(function (r) {
        var out = q !== '' && (r.querySelector('.name') || r).textContent.toLowerCase().indexOf(q) < 0;
        if (out) r.dataset.out = '1'; else delete r.dataset.out;
        r.hidden = out;
      });
      if (target.hasAttribute('data-pages')) page(target, 0);
    });
    // The filter is not one of the form's fields: Enter in it must not send the form.
    input.addEventListener('keydown', function (e) { if (e.key === 'Enter') e.preventDefault(); });
  });

  // Copy buttons: the text of the element they name.
  document.addEventListener('click', function (e) {
    var btn = e.target.closest('[data-copy]');
    if (!btn) return;
    var el = document.getElementById(btn.dataset.copy);
    if (!el) return;
    var done = function () { var t = btn.dataset.label || (btn.dataset.label = btn.textContent); btn.textContent = 'Copied'; setTimeout(function () { btn.textContent = t; }, 1500); };
    // Over plain HTTP, the NAS's usual address, a page has no navigator.clipboard, but it can copy what is selected. If not even that, the text stays selected.
    var select = function () { var r = document.createRange(); r.selectNodeContents(el); var s = getSelection(); s.removeAllRanges(); s.addRange(r); if (document.execCommand('copy')) { s.removeAllRanges(); done(); } };
    if (navigator.clipboard) navigator.clipboard.writeText(el.textContent).then(done, select); else select();
  });

  // After a reload the chosen row is in view again.
  all('.list input:checked').forEach(function (i) { i.closest('label').scrollIntoView({ block: 'nearest' }); });

  // Choosers that reload their form: a share, a space, a filter.
  all('[data-submit]').forEach(function (el) {
    el.addEventListener('change', function () {
      var btn = document.getElementById(el.dataset.submit);
      if (btn) btn.form.requestSubmit(btn);
    });
  });

  // Snippet tabs: one snippet at a time; Copy snippet copies the one shown.
  all('[data-tabs]').forEach(function (bar) {
    var tabs = all('[data-tab]', bar), copy = bar.querySelector('[data-copytab]');
    function pick(tab) {
      tabs.forEach(function (t) {
        var on = t === tab;
        t.classList.toggle('on', on);
        t.setAttribute('aria-pressed', on);
        show(document.getElementById(t.dataset.tab).parentNode, on);
      });
      if (copy) copy.dataset.copy = tab.dataset.tab;
    }
    tabs.forEach(function (t) { t.addEventListener('click', function () { pick(t); }); });
    if (tabs.length) pick(tabs[0]);
  });

  // Bucket name: say at once when S3 clients could not use it. The server decides.
  all('[data-bucketname]').forEach(function (input) {
    var err = input.parentNode.querySelector('[data-nameerr]'), hint = input.parentNode.querySelector('.fhint');
    function check() {
      var bad = input.value !== '' && (!/^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/.test(input.value) || input.value.indexOf('..') >= 0);
      input.classList.toggle('err', bad);
      show(err, bad);
      show(hint, !bad);
    }
    input.addEventListener('input', check);
    check(); // choosing a space reloads the form with the name in it
  });

  // A key's Access: a level counts only under its own choice, so setting one picks that choice.
  all('select[name=every], select[name^="b."]').forEach(function (level) {
    level.addEventListener('change', function () {
      level.form.querySelector('[name=reach][value=' + (level.name === 'every' ? 'all' : 'some') + ']').checked = true;
    });
  });

  // The users of a space: Remove and Add change the boxes, and say what saving will do.
  all('[data-members]').forEach(function (form) {
    var members = form.querySelector('#members'), cands = form.querySelector('#cands'), loses = form.querySelector('[data-loses]');
    function sync() {
      var lost = [];
      all('.mrow', form).forEach(function (row) {
        var on = row.querySelector('input').checked, member = row.hasAttribute('data-member');
        if (!member) (on ? members : cands).appendChild(row);
        row.classList.toggle('gone', member && !on);
        show(row.querySelector('[data-new]'), !member && on);
        show(row.querySelector('[data-gone]'), member && !on);
        show(row.querySelector('[data-remove]'), on);
        show(row.querySelector('[data-undo]'), member && !on);
        show(row.querySelector('[data-add]'), !member && !on);
        if (member && !on) lost.push(row.querySelector('input').value);
      });
      show(loses, lost.length > 0);
      if (loses) loses.textContent = 'Keys of ' + lost.join(' and ') + ' will stop working in this space when you save.';
    }
    form.addEventListener('click', function (e) {
      var btn = e.target.closest('[data-remove], [data-undo], [data-add]');
      if (!btn) return;
      btn.closest('.mrow').querySelector('input').checked = !btn.hasAttribute('data-remove');
      sync();
    });
    // Not on a change of the search: it comes with the mouse press on Add, and moving that row then loses the click.
    form.addEventListener('change', function (e) { if (e.target.name === 'users') sync(); });
    sync();
  });

  // Closing a panel fades it out before the page changes.
  var still = matchMedia('(prefers-reduced-motion: reduce)').matches;
  document.addEventListener('click', function (e) {
    var link = e.target.closest('a[data-close]'), panel = link && link.closest('.panel');
    if (!panel || still || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey) return;
    e.preventDefault();
    panel.classList.add('out');
    setTimeout(function () { location.href = link.href; }, 150); // --t-out in console.css
  });

  // Escape clears a filter that has text. Else it closes the container on top: a confirm over a panel goes back to the panel.
  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Escape') return;
    if (e.target.matches('[data-filter]') && e.target.value !== '') {
      e.target.value = '';
      e.target.dispatchEvent(new Event('input'));
      return;
    }
    var close = all('.scrim a[data-close]').pop();
    if (close) close.click();
  });
})();
