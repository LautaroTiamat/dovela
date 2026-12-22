// Dovela website: progressive enhancement over static pages.
//
// Every page works without this file. With it, the site behaves as a
// single-page app: links load the next page in place (with a view transition
// and prefetching on hover), and the search, theme, language, menu, copy
// buttons, tabs and the table of contents come alive.
//
// Security: runs under a strict CSP (script-src 'self' plus the hashed theme
// script); text is always written with textContent or DOM nodes, never parsed
// as HTML from strings; pages come from this site and are parsed with
// DOMParser, which runs no scripts.
(function () {
  "use strict";

  var doc = document;
  var root = doc.documentElement;
  var reduced = window.matchMedia("(prefers-reduced-motion: reduce)");
  var T = {};
  root.classList.add("js");

  function $(sel, scope) { return (scope || doc).querySelector(sel); }
  function $$(sel, scope) { return Array.prototype.slice.call((scope || doc).querySelectorAll(sel)); }
  function el(tag, cls, text) {
    var e = doc.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }
  function svgIcon(name) {
    var ns = "http://www.w3.org/2000/svg";
    var s = doc.createElementNS(ns, "svg");
    s.setAttribute("class", "i");
    s.setAttribute("aria-hidden", "true");
    var u = doc.createElementNS(ns, "use");
    u.setAttribute("href", "#i-" + name);
    s.appendChild(u);
    return s;
  }
  function t(key, arg) {
    var s = T[key] || key;
    return arg == null ? s : s.replace("%s", function () { return String(arg); });
  }
  function readText() {
    var node = $("#client-text");
    try { T = node ? JSON.parse(node.textContent) : {}; } catch (e) { T = {}; }
  }
  function store(key, value) {
    try { if (value == null) localStorage.removeItem(key); else localStorage.setItem(key, value); } catch (e) { /* private mode */ }
  }
  function animated() { return !reduced.matches; }

  // ───────────────────────────── theme ─────────────────────────────

  var THEMES = [null, "light", "dark"];
  function themeLabel() {
    var cur = root.getAttribute("data-theme");
    var label = cur === "light" ? t("themeLight") : cur === "dark" ? t("themeDark") : t("themeSystem");
    $$("[data-theme-toggle]").forEach(function (b) { b.setAttribute("aria-label", label); b.title = label; });
  }
  function cycleTheme() {
    var cur = root.getAttribute("data-theme");
    var next = THEMES[(THEMES.indexOf(cur) + 1) % THEMES.length];
    var apply = function () {
      if (next) root.setAttribute("data-theme", next); else root.removeAttribute("data-theme");
      store("dovela-theme", next);
      themeLabel();
    };
    if (doc.startViewTransition && animated()) doc.startViewTransition(apply); else apply();
  }

  // ───────────────────────────── navigation ─────────────────────────────

  var cache = new Map();
  var BASE = (function () {
    var link = $('link[rel="icon"]');
    var href = link ? new URL(link.href, location.href).pathname : "/";
    return href.slice(0, href.indexOf("assets/"));
  })();

  function routable(a) {
    if (!a || a.target || a.hasAttribute("download") || a.origin !== location.origin || !$("#app")) return false;
    var p = a.pathname;
    return p.indexOf(BASE) === 0 && /\/$/.test(p) && p !== BASE;
  }
  function samePage(a) { return a.pathname === location.pathname && a.search === location.search; }

  function load(url) {
    var key = url.split("#")[0];
    if (!cache.has(key)) {
      var p = fetch(key, { credentials: "same-origin" }).then(function (r) {
        if (!r.ok) throw new Error(String(r.status));
        return r.text();
      }).then(function (html) { return new DOMParser().parseFromString(html, "text/html"); });
      p.catch(function () { cache.delete(key); });
      cache.set(key, p);
    }
    return cache.get(key);
  }

  function swap(next) {
    ["#top", "#app", "#foot"].forEach(function (sel) {
      var cur = $(sel), nu = $(sel, next);
      if (cur && nu) cur.replaceWith(doc.importNode(nu, true));
    });
    doc.title = next.title;
    root.lang = next.documentElement.lang;
    // The fields of <head> that change from page to page.
    $$("[data-sync]", doc.head).forEach(function (e) { e.remove(); });
    $$("[data-sync]", next.head).forEach(function (e) { doc.head.appendChild(doc.importNode(e, true)); });
  }

  var navId = 0;
  function navigate(url, opts) {
    var id = ++navId;
    root.classList.add("is-loading");
    closeMenu();
    return load(url).then(function (next) {
      if (id !== navId) return;
      if (!$("#app", next)) { location.href = url; return; }
      var done = function () {
        swap(next);
        if (opts.push) history.pushState({}, "", url);
        mount();
        var hash = new URL(url, location.href).hash;
        var target = hash && doc.getElementById(decodeURIComponent(hash.slice(1)));
        if (target) target.scrollIntoView();
        else if (opts.scroll != null) window.scrollTo(0, opts.scroll);
        else window.scrollTo(0, 0);
        var main = $("#content");
        if (main && !hash) main.focus({ preventScroll: true });
      };
      if (doc.startViewTransition && animated()) {
        var vt = doc.startViewTransition(done);
        [vt.ready, vt.finished, vt.updateCallbackDone].forEach(function (p) { if (p) p.catch(function () {}); });
        return vt.updateCallbackDone;
      }
      done();
    }).catch(function () {
      if (id === navId) location.href = url;
    }).then(function () {
      if (id === navId) root.classList.remove("is-loading");
    });
  }

  history.scrollRestoration = "manual";
  window.addEventListener("popstate", function () {
    var y = history.state && typeof history.state.y === "number" ? history.state.y : 0;
    navigate(location.href, { push: false, scroll: y });
  });
  // Remember where each page was scrolled to, for the back button.
  var saveTimer = 0;
  window.addEventListener("scroll", function () {
    clearTimeout(saveTimer);
    saveTimer = setTimeout(function () {
      try { history.replaceState(Object.assign({}, history.state, { y: window.scrollY }), ""); } catch (e) { /* ignore */ }
    }, 120);
  }, { passive: true });

  // Prefetch on hover or touch: the click then feels instant.
  var hoverTimer = 0;
  function prefetch(e) {
    var a = e.target instanceof Element && e.target.closest("a[href]");
    if (!a || !routable(a) || samePage(a)) return;
    clearTimeout(hoverTimer);
    hoverTimer = setTimeout(function () { load(a.href).catch(function () {}); }, e.type === "touchstart" ? 0 : 70);
  }
  doc.addEventListener("pointerover", prefetch);
  doc.addEventListener("touchstart", prefetch, { passive: true });

  // ───────────────────────────── menu ─────────────────────────────

  var lastFocus = null;
  function openMenu() {
    lastFocus = doc.activeElement;
    root.classList.add("menu-open");
    $$("[data-menu]").forEach(function (b) { b.setAttribute("aria-expanded", "true"); });
    var first = $("#sidebar a[aria-current], #sidebar a");
    if (first) first.focus({ preventScroll: true });
  }
  function closeMenu() {
    if (!root.classList.contains("menu-open")) return;
    root.classList.remove("menu-open");
    $$("[data-menu]").forEach(function (b) { b.setAttribute("aria-expanded", "false"); });
    if (lastFocus && lastFocus.focus) lastFocus.focus({ preventScroll: true });
  }
  window.matchMedia("(min-width: 64rem)").addEventListener("change", function (m) { if (m.matches && !$('[data-kind="home"]')) closeMenu(); });

  // ───────────────────────────── search ─────────────────────────────

  var index = null, indexFor = "", results = [], active = -1;

  function fold(s) {
    return String(s).toLowerCase().normalize("NFD").replace(/[\u0300-\u036f]/g, "");
  }
  function openSearch() {
    var dlg = $("#search");
    if (!dlg || dlg.open) return;
    dlg.showModal();
    var input = $("#search-input");
    input.value = "";
    render("");
    input.focus();
    var src = dlg.getAttribute("data-index");
    if (indexFor !== src) {
      index = null;
      indexFor = src;
      $("#search-hint").textContent = t("searchLoading");
      fetch(src).then(function (r) { return r.json(); }).then(function (list) {
        if (indexFor !== src) return;
        index = list.map(function (e) { return { e: e, p: fold(e.p), h: fold(e.h || ""), t: fold(e.t || "") }; });
        $("#search-hint").textContent = $("#search-hint").getAttribute("data-hint") || $("#search-hint").textContent;
        render(input.value);
      }).catch(function () { indexFor = ""; });
    }
  }
  function search(q) {
    var terms = fold(q).split(/\s+/).filter(Boolean);
    if (!terms.length || !index) return [];
    var out = [];
    index.forEach(function (x) {
      var score = 0;
      for (var i = 0; i < terms.length; i++) {
        var w = terms[i], s = 0;
        if (x.h.indexOf(w) >= 0) s += x.h.indexOf(w) === 0 ? 12 : 8;
        if (x.p.indexOf(w) >= 0) s += x.p.indexOf(w) === 0 ? 7 : 4;
        if (x.t.indexOf(w) >= 0) s += 1;
        if (!s) return;
        score += s;
      }
      if (!x.e.h) score += 3; // the page itself
      out.push({ x: x, score: score });
    });
    out.sort(function (a, b) { return b.score - a.score; });
    return out.slice(0, 24).map(function (r) { return r.x.e; });
  }
  // marked writes text with the terms highlighted, as DOM nodes.
  function marked(text, q) {
    var frag = doc.createDocumentFragment();
    var terms = fold(q).split(/\s+/).filter(Boolean);
    var f = fold(text);
    if (f.length !== text.length) { frag.appendChild(doc.createTextNode(text)); return frag; }
    var ranges = [];
    terms.forEach(function (w) {
      var i = f.indexOf(w);
      while (i >= 0) { ranges.push([i, i + w.length]); i = f.indexOf(w, i + w.length); }
    });
    ranges.sort(function (a, b) { return a[0] - b[0]; });
    var at = 0;
    ranges.forEach(function (r) {
      if (r[0] < at) return;
      frag.appendChild(doc.createTextNode(text.slice(at, r[0])));
      frag.appendChild(el("mark", null, text.slice(r[0], r[1])));
      at = r[1];
    });
    frag.appendChild(doc.createTextNode(text.slice(at)));
    return frag;
  }
  // snippet is the part of the text around the first term.
  function snippet(text, q) {
    if (!text) return "";
    var w = fold(q).split(/\s+/).filter(Boolean)[0] || "";
    var i = w ? fold(text).indexOf(w) : -1;
    if (i < 60) return text;
    return "…" + text.slice(i - 40);
  }
  function render(q) {
    var list = $("#search-results"), hint = $("#search-hint"), input = $("#search-input");
    if (!list) return;
    if (!hint.hasAttribute("data-hint")) hint.setAttribute("data-hint", hint.textContent);
    results = search(q);
    active = results.length ? 0 : -1;
    list.textContent = "";
    results.forEach(function (r, i) {
      var li = el("li");
      li.id = "sr-" + i;
      li.setAttribute("role", "option");
      li.setAttribute("aria-selected", i === active ? "true" : "false");
      var a = el("a");
      a.href = r.u;
      var where = el("span", "res-where");
      where.appendChild(svgIcon(r.h ? "hash" : "book"));
      where.appendChild(doc.createTextNode(r.p));
      a.appendChild(where);
      var title = el("span", "res-title");
      title.appendChild(marked(r.h || r.p, q));
      a.appendChild(title);
      if (r.t) {
        var tx = el("span", "res-text");
        tx.appendChild(marked(snippet(r.t, q), q));
        a.appendChild(tx);
      }
      li.appendChild(a);
      list.appendChild(li);
    });
    input.setAttribute("aria-expanded", results.length ? "true" : "false");
    if (active >= 0) input.setAttribute("aria-activedescendant", "sr-0"); else input.removeAttribute("aria-activedescendant");
    hint.hidden = !!results.length;
    if (!results.length) hint.textContent = q.trim() && index ? t("searchNone", q.trim()) : index || !q ? hint.getAttribute("data-hint") : t("searchLoading");
  }
  function move(d) {
    if (!results.length) return;
    var items = $$("#search-results li");
    active = (active + d + items.length) % items.length;
    items.forEach(function (li, i) { li.setAttribute("aria-selected", i === active ? "true" : "false"); });
    items[active].scrollIntoView({ block: "nearest" });
    $("#search-input").setAttribute("aria-activedescendant", items[active].id);
  }
  function closeSearch() { var d = $("#search"); if (d && d.open) d.close(); }

  // ───────────────────────────── widgets ─────────────────────────────

  function copy(text, button) {
    var label = $(".copy-label", button);
    var done = function (ok) {
      button.classList.toggle("is-done", ok);
      label.textContent = ok ? t("copied") : t("copyFailed");
      setTimeout(function () { button.classList.remove("is-done"); label.textContent = t("copy"); }, 1600);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(text).then(function () { done(true); }, function () { done(false); });
    else done(false);
  }

  function selectTab(tab) {
    var list = tab.closest('[role="tablist"]');
    $$('[role="tab"]', list).forEach(function (x) {
      var on = x === tab;
      x.setAttribute("aria-selected", on ? "true" : "false");
      x.tabIndex = on ? 0 : -1;
      var panel = doc.getElementById(x.getAttribute("aria-controls"));
      if (panel) panel.hidden = !on;
    });
  }

  var spy = null, reveal = null;
  function mountToc() {
    if (spy) spy.disconnect();
    var links = $$(".toc a[href^='#']").filter(function (a) { return a.getAttribute("href").length > 1 && a.getAttribute("href") !== "#top"; });
    if (!links.length || !("IntersectionObserver" in window)) return;
    var byId = {};
    links.forEach(function (a) { byId[decodeURIComponent(a.getAttribute("href").slice(1))] = a; });
    var visible = {};
    spy = new IntersectionObserver(function (entries) {
      entries.forEach(function (en) { visible[en.target.id] = en.isIntersecting; });
      var heads = $$(".prose h2[id], .prose h3[id]");
      var cur = null;
      for (var i = 0; i < heads.length; i++) {
        if (heads[i].getBoundingClientRect().top < window.innerHeight * 0.35) cur = heads[i].id;
      }
      links.forEach(function (a) { a.classList.remove("is-active"); });
      if (cur && byId[cur]) byId[cur].classList.add("is-active");
    }, { rootMargin: "0px 0px -60% 0px" });
    $$(".prose h2[id], .prose h3[id]").forEach(function (h) { if (byId[h.id]) spy.observe(h); });
  }

  function mountReveal() {
    if (reveal) reveal.disconnect();
    var items = $$(".reveal:not(.is-in)");
    if (!("IntersectionObserver" in window) || !animated()) { items.forEach(function (e) { e.classList.add("is-in"); }); return; }
    reveal = new IntersectionObserver(function (entries) {
      entries.forEach(function (en) {
        if (en.isIntersecting) { en.target.classList.add("is-in"); reveal.unobserve(en.target); }
      });
    }, { rootMargin: "0px 0px -8% 0px", threshold: 0.08 });
    items.forEach(function (e) { reveal.observe(e); });
  }

  function mount() {
    readText();
    themeLabel();
    $$("[data-copy]").forEach(function (b) {
      b.hidden = false;
      var l = $(".copy-label", b);
      if (l && !l.textContent) l.textContent = t("copy");
      b.setAttribute("aria-label", t("copy"));
    });
    if (/Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent)) $$("[data-shortcut]").forEach(function (k) { k.textContent = "⌘ K"; });
    mountToc();
    mountReveal();
  }

  // ───────────────────────────── events ─────────────────────────────

  doc.addEventListener("click", function (e) {
    if (e.defaultPrevented || e.button !== 0) return;
    var target = e.target instanceof Element ? e.target : null;
    if (!target) return;
    var plain = !(e.metaKey || e.ctrlKey || e.shiftKey || e.altKey);

    if (target.closest("[data-theme-toggle]")) { cycleTheme(); return; }
    if (target.closest("[data-search]")) { openSearch(); return; }
    if (target.closest("[data-search-close]")) { closeSearch(); return; }
    var dlg = $("#search");
    if (dlg && target === dlg) { dlg.close(); return; } // the backdrop
    if (target.closest("[data-menu]")) { if (root.classList.contains("menu-open")) closeMenu(); else openMenu(); return; }
    if (target.closest("[data-menu-close]")) { closeMenu(); return; }
    var cp = target.closest("[data-copy]");
    if (cp) {
      var code = cp.closest(".code");
      if (code) copy($("pre", code).textContent.replace(/\n$/, ""), cp);
      return;
    }
    var tab = target.closest('[role="tablist"] [role="tab"]');
    if (tab) { selectTab(tab); return; }

    var a = target.closest("a[href]");
    if (!a) return;
    var lang = a.getAttribute("data-lang");
    if (lang) store("dovela-lang", lang);
    if (!plain || !routable(a)) return;
    closeSearch();
    if (samePage(a) && a.hash) { closeMenu(); return; } // the browser scrolls
    e.preventDefault();
    try { history.replaceState(Object.assign({}, history.state, { y: window.scrollY }), ""); } catch (err) { /* ignore */ }
    navigate(a.href, { push: true });
  });

  doc.addEventListener("keydown", function (e) {
    var dlg = $("#search");
    var typing = e.target instanceof Element && e.target.closest("input, textarea, select, [contenteditable]");
    if ((e.key === "k" || e.key === "K") && (e.ctrlKey || e.metaKey)) { e.preventDefault(); if (dlg && dlg.open) closeSearch(); else openSearch(); return; }
    if (e.key === "/" && !typing && !(dlg && dlg.open)) { e.preventDefault(); openSearch(); return; }
    if (e.key === "Escape" && root.classList.contains("menu-open")) { closeMenu(); return; }
    if (dlg && dlg.open && e.target.id === "search-input") {
      if (e.key === "ArrowDown") { e.preventDefault(); move(1); }
      else if (e.key === "ArrowUp") { e.preventDefault(); move(-1); }
      else if (e.key === "Enter" && active >= 0) {
        e.preventDefault();
        var link = $("#sr-" + active + " a");
        if (link) link.click();
      }
    }
    var tab = e.target instanceof Element && e.target.closest('[role="tablist"] [role="tab"]');
    if (tab && (e.key === "ArrowRight" || e.key === "ArrowLeft" || e.key === "Home" || e.key === "End")) {
      var tabs = $$('[role="tab"]', tab.closest('[role="tablist"]'));
      var i = tabs.indexOf(tab);
      var n = e.key === "Home" ? 0 : e.key === "End" ? tabs.length - 1 : (i + (e.key === "ArrowRight" ? 1 : -1) + tabs.length) % tabs.length;
      e.preventDefault();
      selectTab(tabs[n]);
      tabs[n].focus();
    }
  });

  var searchTimer = 0;
  doc.addEventListener("input", function (e) {
    if (e.target.id !== "search-input") return;
    clearTimeout(searchTimer);
    var q = e.target.value;
    searchTimer = setTimeout(function () { render(q); }, 60);
  });

  // The system theme changing: the label of the toggle names it.
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", themeLabel);

  if (doc.readyState === "loading") doc.addEventListener("DOMContentLoaded", mount); else mount();
})();
