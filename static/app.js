/* app.js — four small jobs and nothing else.
 *
 *   1. Preload the next duel's covers, so a run of six taps does not wait on an
 *      image each time.
 *   2. Arrow keys on a duel.
 *   3. Narrow the hundred-book listbox on the round page.
 *   4. Keep an unsent note in localStorage, because losing four paragraphs
 *      about Middlemarch to a stray back button would end the feature.
 *
 * All four are progressive enhancement. Every page works with this file
 * blocked; it just works less pleasantly.
 *
 * No framework, no build step, no bundler. It is loaded as an external file
 * because the Content-Security-Policy on this host allows no inline script —
 * see the note at the top of app.css.
 */
(function () {
  'use strict';

  /* --- 1. preload the next pair --------------------------------------- */

  // The server works out which two covers the following question could need —
  // one for each way this one is answered — and lists them in a data attribute.
  // Fetching them now means the next page paints immediately.
  var duel = document.querySelector('[data-preload]');
  if (duel) {
    duel.dataset.preload.split(/\s+/).forEach(function (url) {
      if (!url) return;
      var img = new Image();
      img.decoding = 'async';
      img.src = url;
    });
  }

  /* --- 2. arrow keys -------------------------------------------------- */

  var keyed = Array.prototype.slice.call(document.querySelectorAll('[data-key]'));
  if (keyed.length) {
    document.addEventListener('keydown', function (e) {
      // Never steal a key from somebody typing, and leave modified presses to
      // the browser.
      if (e.metaKey || e.ctrlKey || e.altKey) return;
      var tag = (e.target.tagName || '').toLowerCase();
      if (tag === 'input' || tag === 'textarea' || tag === 'select') return;

      for (var i = 0; i < keyed.length; i++) {
        if (keyed[i].dataset.key === e.key) {
          e.preventDefault();
          keyed[i].click();
          return;
        }
      }
    });
  }

  /* --- 3. narrow a long list ------------------------------------------ */

  // Two users: the hundred-book listbox on the round page, and the shelf grid.
  //
  // All of it is progressive enhancement. The round picker's options are
  // complete without this, and the shelf search is a real GET form that the
  // server answers — so with JavaScript off both still work, just with a page
  // load. Here we answer the same query without the round trip.
  Array.prototype.forEach.call(document.querySelectorAll('[data-filter]'), function (box) {
    var target = document.getElementById(box.dataset.filter);
    if (!target) return;
    var counter = document.getElementById(box.dataset.filterCount);
    var field = box.tagName === 'INPUT' ? box : box.querySelector('input[type="search"], input[name="q"]');
    if (!field) return;

    var isSelect = target.tagName === 'SELECT';
    // A <select> has its options rebuilt; anything else gets its children
    // hidden. Hiding would be simpler for both, but Safari ignores
    // display:none on an <option>, so filtering by hiding appears to work
    // everywhere except there — and there it silently does nothing.
    var items = Array.prototype.map.call(
      isSelect ? target.options : target.children,
      function (el) {
        return {
          el: el,
          value: el.value,
          text: el.textContent,
          hay: (el.dataset.search || el.textContent).toLowerCase()
        };
      });

    function render() {
      // Every word must match, so "austen pers" finds Persuasion while neither
      // word alone would narrow it much.
      var terms = field.value.toLowerCase().split(/\s+/).filter(Boolean);
      var keep = items.filter(function (o) {
        return terms.every(function (t) { return o.hay.indexOf(t) !== -1; });
      });

      if (isSelect) {
        var chosen = target.value;
        target.textContent = '';
        keep.forEach(function (o) {
          var opt = document.createElement('option');
          opt.value = o.value;
          opt.textContent = o.text;
          target.appendChild(opt);
        });
        // Keep the current choice if it survived; otherwise take the first
        // match, so Enter submits the obvious thing.
        if (keep.length) {
          var stillThere = keep.some(function (o) { return o.value === chosen; });
          target.value = stillThere ? chosen : keep[0].value;
        }
      } else {
        var shown = {};
        keep.forEach(function (o) { shown[o.hay] = true; });
        items.forEach(function (o) { o.el.hidden = !shown[o.hay]; });
      }

      if (counter) {
        if (!terms.length) {
          counter.textContent = '';
        } else if (!keep.length) {
          counter.textContent = 'nothing matches';
        } else {
          counter.textContent = keep.length + ' of ' + items.length;
        }
      }
    }

    field.addEventListener('input', render);

    if (isSelect) {
      // Enter in the search box would otherwise submit the form, starting a
      // round for whatever happened to be selected. Move to the list instead.
      field.addEventListener('keydown', function (e) {
        if (e.key === 'Enter') {
          e.preventDefault();
          target.focus();
        }
      });
    } else if (box.tagName === 'FORM') {
      // The form is the no-JS path. With JS the list is already filtered, so
      // submitting would only reload the page to show what is on screen.
      box.addEventListener('submit', function (e) { e.preventDefault(); });
    }

    render();
  });

  /* --- 4. draft rescue ------------------------------------------------ */

  // Every form that wants this carries data-draft="<a stable key>". The draft
  // is cleared on submit, so a saved verdict does not come back as a ghost over
  // the stored one on the next visit.
  var PREFIX = 'classics.draft.';

  function storage() {
    // A private window, or a browser set to block site data, throws on access
    // rather than returning null. The editor must still work.
    try {
      var k = PREFIX + 'probe';
      window.localStorage.setItem(k, '1');
      window.localStorage.removeItem(k);
      return window.localStorage;
    } catch (e) {
      return null;
    }
  }

  var store = storage();
  if (!store) return;

  Array.prototype.forEach.call(document.querySelectorAll('[data-draft]'), function (form) {
    var area = form.querySelector('textarea');
    if (!area) return;
    var key = PREFIX + form.dataset.draft;

    // Only restore over an empty box. If the server sent back a saved verdict,
    // that is the real one and a stale draft must not overwrite it.
    try {
      var saved = store.getItem(key);
      if (saved && !area.value.trim()) area.value = saved;
    } catch (e) { /* unreadable storage is not worth a broken page */ }

    var timer = null;
    area.addEventListener('input', function () {
      // Debounced: this fires on every keystroke otherwise, and localStorage
      // writes are synchronous.
      if (timer) window.clearTimeout(timer);
      timer = window.setTimeout(function () {
        try {
          if (area.value.trim()) {
            store.setItem(key, area.value);
          } else {
            store.removeItem(key);
          }
        } catch (e) { /* quota, or a private window */ }
      }, 400);
    });

    form.addEventListener('submit', function () {
      try { store.removeItem(key); } catch (e) { /* nothing to do */ }
    });
  });
})();
