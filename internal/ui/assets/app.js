// Dovela docs UI: progressive enhancement over server-rendered pages.
//
// Every page works without this file. With it, the docs behave as a single-page
// app (in-place navigation with view transitions and prefetching), the theme
// switches without a reload, and the search palette, try-it console, copy
// buttons, tabs and filters come alive.
//
// Security: runs under a strict CSP (script-src 'self'); data is always written
// with textContent or DOM nodes, never parsed as HTML from strings (pages come
// from the docs server itself and are parsed with DOMParser, which runs no
// scripts); the API key and the cookie values typed into the console live only
// in memory; requests to the API omit the docs session cookie.
(function () {
  "use strict";

  var doc = document;
  var root = doc.documentElement;
  var PREFIX = root.getAttribute("data-prefix") || "";
  var reduced = window.matchMedia("(prefers-reduced-motion: reduce)");
  var T = readText();

  // A view transition the browser skips (another one started, the tab was
  // hidden, the other page did not opt in) rejects its promises. Nothing
  // depends on them, so every transition, in-page or across a full page load
  // (pageswap, pagereveal), has them settled quietly.
  function settle(vt) {
    if (vt) {
      [vt.ready, vt.finished, vt.updateCallbackDone].forEach(function (p) {
        if (p) p.catch(function () {});
      });
    }
    return vt;
  }
  addEventListener("pageswap", function (e) { settle(e.viewTransition); });
  addEventListener("pagereveal", function (e) { settle(e.viewTransition); });

  // ───────────────────────────── helpers ─────────────────────────────

  function $(sel, scope) { return (scope || doc).querySelector(sel); }
  function $$(sel, scope) { return Array.prototype.slice.call((scope || doc).querySelectorAll(sel)); }
  function el(tag, cls, text) {
    var e = doc.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }
  function t(key, arg) {
    var s = T[key] || key;
    return arg == null ? s : s.replace("%s", function () { return String(arg); }); // "$&" in arg is text
  }
  // tn counts: "1 row" uses key + "1", every other number uses key.
  function tn(key, n) {
    return t(Number(n) === 1 ? key + "1" : key, n);
  }
  function readText() {
    var node = doc.getElementById("dovela-i18n");
    try { return node ? JSON.parse(node.textContent) : {}; } catch (e) { return {}; }
  }
  function csrf() {
    var m = $('meta[name="dovela-csrf"]');
    return m ? m.getAttribute("content") : "";
  }
  function animated() { return !reduced.matches; }
  function sprite() {
    var use = $("svg.i use");
    return use ? (use.getAttribute("href") || "").split("#")[0] : PREFIX + "/assets/icons.svg";
  }
  function icon(name) {
    var ns = "http://www.w3.org/2000/svg";
    var svg = doc.createElementNS(ns, "svg");
    svg.setAttribute("class", "i");
    svg.setAttribute("aria-hidden", "true");
    svg.setAttribute("focusable", "false");
    var use = doc.createElementNS(ns, "use");
    use.setAttribute("href", sprite() + "#" + name);
    svg.appendChild(use);
    return svg;
  }
  function setIcon(host, name) {
    var use = $("svg.i use", host);
    if (use) use.setAttribute("href", sprite() + "#" + name);
  }
  function fold(s) {
    return String(s || "").toLowerCase().normalize("NFD").replace(/[\u0300-\u036f]/g, "");
  }
  function typing(target) {
    return target && (target.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(target.tagName));
  }
  function samePage(u) {
    return u.pathname + u.search === location.pathname + location.search;
  }
  function cssEscape(s) {
    return window.CSS && CSS.escape ? CSS.escape(s) : String(s).replace(/["\\]/g, "\\$&");
  }

  // ───────────────────────────── toasts and copying ─────────────────────────────

  function toast(message, kind) {
    var box = $(".toasts");
    if (!box) return;
    var node = el("div", "toast toast-" + (kind || "ok"));
    node.appendChild(icon(kind === "err" ? "alert" : "check"));
    node.appendChild(el("span", null, message));
    box.appendChild(node);
    while (box.children.length > 3) box.removeChild(box.firstChild);
    setTimeout(function () {
      node.classList.add("is-leaving");
      setTimeout(function () { node.remove(); }, 320);
    }, 2600);
  }

  function copy(text, button, message) {
    var done = function (ok) {
      toast(ok ? (message || t("copied")) : t("copyFailed"), ok ? "ok" : "err");
      if (ok && button) {
        button.classList.add("is-done");
        setTimeout(function () { button.classList.remove("is-done"); }, 1400);
      }
    };
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(function () { done(true); }, function () { done(false); });
      return;
    }
    // Plain-HTTP fallback: a detached, off-screen textarea.
    var area = el("textarea", "vh");
    area.value = text;
    area.setAttribute("readonly", "");
    doc.body.appendChild(area);
    area.select();
    var ok = false;
    try { ok = doc.execCommand("copy"); } catch (e) { ok = false; }
    area.remove();
    done(ok);
  }

  // ───────────────────────────── theme ─────────────────────────────

  function themeColor() {
    var theme = root.getAttribute("data-theme");
    $$('meta[name="theme-color"]').forEach(function (m, i) {
      var dark = theme === "dark" || (theme !== "light" && i === 1);
      m.setAttribute("content", dark ? "#0c0c0f" : "#ffffff");
    });
  }

  function setTheme(value, origin) {
    if (!/^(system|light|dark)$/.test(value)) return;
    var cookie = "dovela_docs_theme=" + value + "; Path=" + PREFIX + "/; Max-Age=31536000; SameSite=Lax";
    if (location.protocol === "https:") cookie += "; Secure";
    doc.cookie = cookie;
    var apply = function () {
      root.setAttribute("data-theme", value);
      $$('[data-pref="theme"]').forEach(function (a) {
        if (a.getAttribute("data-value") === value) a.setAttribute("aria-current", "true");
        else a.removeAttribute("aria-current");
      });
      themeColor();
    };
    if (!doc.startViewTransition || !animated() || !origin) { apply(); return; }
    // A circle grows from the clicked control and reveals the new theme.
    var r = origin.getBoundingClientRect();
    var x = r.left + r.width / 2, y = r.top + r.height / 2;
    var radius = Math.hypot(Math.max(x, innerWidth - x), Math.max(y, innerHeight - y));
    root.style.setProperty("--vt-x", x + "px");
    root.style.setProperty("--vt-y", y + "px");
    root.style.setProperty("--vt-r", radius + "px");
    root.classList.add("vt-theme");
    var done = function () { root.classList.remove("vt-theme"); };
    settle(doc.startViewTransition(apply)).finished.then(done, done);
  }

  // ───────────────────────────── router ─────────────────────────────

  var current = location.pathname + location.search;
  var inflight = null;
  var cache = new Map();
  if ("scrollRestoration" in history) history.scrollRestoration = "manual";

  // Only docs pages are routed in place; downloads, JSON, assets and the
  // sign-in flow always go to the browser.
  function routable(a) {
    if (!a || !a.href || a.hasAttribute("download")) return false;
    if (a.target && a.target !== "_self") return false;
    if (a.origin !== location.origin) return false;
    var p = a.pathname;
    if (p !== PREFIX && p !== PREFIX + "/" && p.indexOf(PREFIX + "/") !== 0) return false;
    var rest = p.slice(PREFIX.length);
    return !/^\/(assets|diagrams|api)\/|\.(json|mmd|svg)$|^\/(login|logout)(\/|$)/.test(rest);
  }

  function load(url, fresh) {
    var hit = !fresh && cache.get(url);
    if (hit && Date.now() - hit.at < 20000) return hit.promise;
    var promise = fetch(url, {
      credentials: "same-origin",
      headers: { Accept: "text/html" },
      cache: "no-store"
    }).then(function (res) {
      return res.text().then(function (html) {
        return { url: res.url, type: res.headers.get("Content-Type") || "", html: html };
      });
    });
    if (!fresh) {
      cache.set(url, { at: Date.now(), promise: promise });
      if (cache.size > 24) cache.delete(cache.keys().next().value);
      promise.catch(function () { cache.delete(url); });
    }
    return promise;
  }

  function loadbar(on) {
    var bar = $(".loadbar");
    if (!bar) return;
    if (on) {
      bar.classList.remove("is-done");
      void bar.offsetWidth;
      bar.classList.add("is-loading");
    } else if (bar.classList.contains("is-loading")) {
      bar.classList.remove("is-loading");
      bar.classList.add("is-done");
    }
  }

  function navigate(href, opts) {
    opts = opts || {};
    var target = new URL(href, location.href);
    var hash = target.hash;
    target.hash = "";
    var ticket = {};
    inflight = ticket;
    var slow = setTimeout(function () { loadbar(true); }, 120);
    if (opts.push) history.replaceState(Object.assign({}, history.state, { y: scrollY }), "");

    return load(target.href, opts.fresh).then(function (res) {
      if (inflight !== ticket) return;
      var final = new URL(res.url || target.href);
      // Signed out, or not a docs page: let the browser handle it.
      if (final.pathname === PREFIX + "/login" || res.type.indexOf("text/html") !== 0) {
        location.assign(target.href + hash);
        return;
      }
      var next = new DOMParser().parseFromString(res.html, "text/html");
      var page = $("main .page", next);
      if (!page || !$(".topbar", next) || !$("main .page")) {
        location.assign(target.href + hash);
        return;
      }
      var url = final.href.replace(/#.*$/, "");
      if (opts.push) history.pushState({ y: 0 }, "", url);
      else if (opts.replace) history.replaceState({ y: opts.y || 0 }, "", url);
      current = final.pathname + final.search;
      var whole = next.documentElement.getAttribute("lang") !== root.getAttribute("lang");
      return swap(function () { apply(next, page, whole); }).then(function () {
        if (hash && typeof opts.y !== "number") location.replace(url + hash);
        else window.scrollTo({ top: opts.y || 0, behavior: "instant" });
        var main = $("#main");
        if (main && opts.focus !== false) main.focus({ preventScroll: true });
        var live = $("#route-announcer");
        if (live) live.textContent = t("navigated", doc.title);
      });
    }).catch(function () {
      if (inflight !== ticket) return;
      toast(t("navFailed"), "err");
      setTimeout(function () { location.assign(target.href + hash); }, 600);
    }).finally(function () {
      clearTimeout(slow);
      if (inflight === ticket) {
        inflight = null;
        loadbar(false);
      }
    });
  }

  function swap(update) {
    if (doc.startViewTransition && animated() && doc.visibilityState === "visible") {
      return settle(doc.startViewTransition(update)).updateCallbackDone.catch(function () {});
    }
    update();
    return Promise.resolve();
  }

  function apply(next, page, whole) {
    unmount();
    doc.title = next.title;
    var meta = $('meta[name="dovela-csrf"]', next);
    var mine = $('meta[name="dovela-csrf"]');
    if (meta && mine) mine.setAttribute("content", meta.getAttribute("content"));
    if (whole) {
      // The language changed: every label on the page is different.
      root.setAttribute("lang", next.documentElement.getAttribute("lang"));
      var text = $("#dovela-i18n", next);
      var own = $("#dovela-i18n");
      if (text && own) own.textContent = text.textContent;
      T = readText();
      search = null;
      cache.clear();
      doc.body.replaceWith(doc.adoptNode(next.body));
    } else {
      $("main .page").replaceWith(doc.adoptNode(page));
      syncSidebar();
      var logout = $('.logout input[name="csrf"]');
      var fresh = $('.logout input[name="csrf"]', next);
      if (logout && fresh) logout.value = fresh.value;
      // The language and theme links point back at the page being shown.
      $$("[data-pref]").forEach(function (a) {
        var twin = $('[data-pref="' + a.getAttribute("data-pref") + '"][data-value="' + a.getAttribute("data-value") + '"]', next);
        if (twin) a.setAttribute("href", twin.getAttribute("href"));
      });
    }
    closeSidebar();
    mount();
  }

  function syncSidebar() {
    $$(".sidebar a[href]").forEach(function (a) {
      if (a.hasAttribute("download")) return;
      if (a.pathname === location.pathname) a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    });
  }

  function closeSidebar() {
    var side = $("#sidebar");
    if (!side || !side.hidePopover) return;
    try { if (side.matches(":popover-open")) side.hidePopover(); } catch (e) { /* not a popover here */ }
  }

  function go(href) {
    var u = new URL(href, location.href);
    if (samePage(u)) {
      if (u.hash) location.assign(u.hash);
      return;
    }
    var a = doc.createElement("a");
    a.href = u.href;
    if (routable(a)) navigate(u.href, { push: true });
    else location.assign(u.href);
  }

  // The browser leaves scrolling to this page, so every history entry keeps
  // where the reader was: Back, Forward and a reload return there.
  var scrolled = 0;
  function keepScroll() {
    clearTimeout(scrolled);
    scrolled = 0;
    // While another page loads, the entry is already that page's.
    if (inflight || location.pathname + location.search !== current) return;
    if (history.state && history.state.y === scrollY) return;
    history.replaceState(Object.assign({}, history.state, { y: scrollY }), "");
  }
  window.addEventListener("scroll", function () {
    clearTimeout(scrolled);
    scrolled = setTimeout(keepScroll, 120);
  }, { passive: true });

  function anchor() {
    try { return doc.getElementById(decodeURIComponent(location.hash.slice(1))); } catch (e) { return null; }
  }

  window.addEventListener("popstate", function (e) {
    var y = e.state && typeof e.state.y === "number" ? e.state.y : null;
    if (location.pathname + location.search === current) {
      // Back on the page being shown: a page still loading is not wanted.
      inflight = null;
      loadbar(false);
      var node = location.hash && y === null ? anchor() : null;
      if (node) node.scrollIntoView();
      else if (!location.hash || y !== null) window.scrollTo({ top: y || 0, behavior: "instant" });
      return;
    }
    navigate(location.href, { y: y, focus: false });
  });

  // ───────────────────────────── search palette ─────────────────────────────

  var search = null;
  var results = [];
  var active = -1;
  var KIND_ICON = { page: "book", endpoint: "route", table: "table", error: "alert", usecase: "workflow" };

  function loadSearch() {
    if (!search) {
      search = fetch(PREFIX + "/search.json", { credentials: "same-origin", headers: { Accept: "application/json" }, cache: "no-store" })
        .then(function (res) {
          if (res.status === 401) throw new Error("expired");
          if (!res.ok) throw new Error(String(res.status));
          return res.json();
        })
        .then(function (items) {
          return items.map(function (it) {
            it.f = fold([it.t, it.s, it.m, it.x].join(" "));
            it.ft = fold(it.t);
            return it;
          });
        });
      search.catch(function (err) {
        search = null;
        toast(err && err.message === "expired" ? t("expired") : t("navFailed"), "err");
      });
    }
    return search;
  }

  function openPalette() {
    var dlg = $("#palette");
    if (!dlg || dlg.open || !dlg.showModal) return false;
    var input = $("#palette-q", dlg);
    input.value = "";
    dlg.showModal();
    input.focus();
    loadSearch().then(function () { renderPalette(""); }, function () {});
    return true;
  }

  function rank(items, q) {
    var terms = fold(q).split(/\s+/).filter(Boolean);
    if (!terms.length) {
      return items.filter(function (it) { return it.k === "page" || it.k === "endpoint"; }).slice(0, 60);
    }
    var whole = terms.join(" ");
    var out = [];
    items.forEach(function (it) {
      for (var i = 0; i < terms.length; i++) if (it.f.indexOf(terms[i]) < 0) return;
      var score = 10;
      if (it.ft === whole) score += 120;
      else if (it.ft.indexOf(whole) === 0) score += 80;
      else if (it.ft.indexOf(whole) >= 0) score += 50;
      if (it.k === "page") score += 6;
      else if (it.k === "endpoint") score += 4;
      out.push({ it: it, score: score - it.t.length / 100 });
    });
    out.sort(function (a, b) { return b.score - a.score; });
    return out.slice(0, 60).map(function (r) { return r.it; });
  }

  function highlight(text, q) {
    var frag = doc.createDocumentFragment();
    var needle = String(q || "").trim().toLowerCase();
    var at = needle ? text.toLowerCase().indexOf(needle) : -1;
    if (at < 0) { frag.appendChild(doc.createTextNode(text)); return frag; }
    frag.appendChild(doc.createTextNode(text.slice(0, at)));
    frag.appendChild(el("mark", null, text.slice(at, at + needle.length)));
    frag.appendChild(doc.createTextNode(text.slice(at + needle.length)));
    return frag;
  }

  function renderPalette(q) {
    var dlg = $("#palette");
    if (!dlg || !search) return;
    search.then(function (items) {
      var list = $("#palette-list", dlg), empty = $(".palette-empty", dlg), input = $("#palette-q", dlg);
      if (input.value !== q) return; // a newer keystroke will render
      results = rank(items, q);
      list.textContent = "";
      results.forEach(function (it, i) {
        var li = el("li", "pi");
        li.id = "pi-" + i;
        li.setAttribute("role", "option");
        li.setAttribute("aria-selected", "false");
        li.setAttribute("data-index", String(i));
        if (it.k === "endpoint" && it.m) {
          li.appendChild(el("span", "method m-" + it.m.toLowerCase(), it.m));
        } else {
          var box = el("span", "pi-icon");
          box.appendChild(icon(KIND_ICON[it.k] || "hash"));
          li.appendChild(box);
        }
        var text = el("span", "pi-text");
        // Long paths and summaries are cut and scroll while selected.
        var title = el("span", "pi-title mq" + (it.k === "page" ? "" : " is-code"));
        var titleText = el("span", "mq-t");
        titleText.appendChild(highlight(it.t, q));
        title.appendChild(titleText);
        text.appendChild(title);
        if (it.s) {
          var sub = el("span", "pi-sub mq");
          sub.appendChild(el("span", "mq-t", it.s));
          text.appendChild(sub);
        }
        li.appendChild(text);
        li.appendChild(el("span", "pill pi-kind", t("kind." + it.k)));
        list.appendChild(li);
      });
      watchPalette(list);
      empty.hidden = results.length > 0;
      list.hidden = results.length === 0;
      input.setAttribute("aria-expanded", results.length ? "true" : "false");
      select(results.length ? 0 : -1);
    }, function () {});
  }

  function select(i) {
    var list = $("#palette-list"), input = $("#palette-q");
    if (!list || !input) return;
    var items = $$(".pi", list);
    if (!items.length || i < 0) { active = -1; input.removeAttribute("aria-activedescendant"); return; }
    active = (i + items.length) % items.length;
    items.forEach(function (li, n) { li.setAttribute("aria-selected", n === active ? "true" : "false"); });
    input.setAttribute("aria-activedescendant", items[active].id);
    items[active].scrollIntoView({ block: "nearest" });
  }

  function choose(i) {
    var it = results[i];
    var dlg = $("#palette");
    if (!it) return;
    if (dlg && dlg.open) dlg.close();
    go(it.u);
  }

  // ───────────────────────────── SQL ─────────────────────────────
  // A small tokenizer and formatter for the statements a simulation captured.
  // It never changes the statement: it only adds line breaks and indentation
  // between tokens, so the copied text runs as it is. Tokens written together
  // stay together (>=, ::, N'x'): the tokenizer does not know every operator.

  var SQL_KW = {};
  ("select from where and or not in is null like ilike between exists as on using join inner left right full outer cross natural " +
    "insert into values update set delete returning output inserted deleted merge matched order group by having limit offset fetch " +
    "next first rows row only top distinct union all intersect except case when then else end asc desc nulls with recursive over " +
    "partition begin commit rollback savepoint release transaction default true false collate escape conflict do nothing")
    .split(" ").forEach(function (w) { SQL_KW[w] = 1; });
  var SQL_BREAK = {
    select: 1, from: 1, where: 1, group: 1, order: 1, having: 1, limit: 1, offset: 1, fetch: 1, values: 1, set: 1,
    returning: 1, output: 1, union: 1, intersect: 1, except: 1, insert: 1, update: 1, delete: 1, merge: 1,
    join: 1, left: 1, right: 1, inner: 1, full: 1, cross: 1
  };
  var SQL_JOIN = { left: 1, right: 1, inner: 1, full: 1, cross: 1, outer: 1, natural: 1 };
  var SQL_COND = { where: 1, having: 1, join: 1, left: 1, right: 1, inner: 1, full: 1, cross: 1 };
  var SQL_TABLE = { into: 1, table: 1, from: 1, join: 1, update: 1 }; // a name after these is a table

  // isCall reports whether the word at i names a function: it is followed by
  // "(", it is not a keyword (LEFT and RIGHT are both) and it is not a table.
  function isCall(tokens, i) {
    var tk = tokens[i], next = tokens[i + 1], prev = tokens[i - 1];
    if (!tk || tk.type !== "word" || !next || next.v !== "(") return false;
    var low = tk.v.toLowerCase();
    if (SQL_KW[low] && !(low === "left" || low === "right")) return false;
    return !(prev && prev.type === "word" && SQL_TABLE[prev.v.toLowerCase()]);
  }

  function sqlTokens(sql) {
    var re = /(--[^\n]*|\/\*[\s\S]*?\*\/)|('(?:''|[^'])*'?|\$((?:[\p{L}_][\p{L}\p{N}_]*)?)\$[\s\S]*?\$\3\$)|("(?:""|[^"])*"?|`[^`]*`?|\[[^\]]*\]?)|(@@?[\p{L}\p{N}_]+|\$\d+|\?)|(\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)|(#{0,2}[\p{L}_][\p{L}\p{M}\p{N}_$#]*)|(\s+)|([\s\S])/gu;
    var out = [], space = false, m;
    while ((m = re.exec(sql))) {
      if (m[8]) { space = true; continue; }
      // space: the token had white space before it.
      out.push({ type: m[1] ? "com" : m[2] ? "str" : m[4] ? "id" : m[5] ? "param" : m[6] ? "num" : m[7] ? "word" : "op", v: m[0], space: space });
      space = false;
    }
    return out;
  }

  // unsafeSQL reports whether the dialect decides where a token ends: a
  // backslash before a quote (an escape in MySQL, a plain character in the
  // others) or a "#" comment. Those statements are shown as they are.
  function unsafeSQL(sql, tokens) {
    return tokens.some(function (tk, i) {
      if (tk.type === "str") return tk.v.charAt(0) === "'" && /\\'/.test(tk.v);
      if (tk.v === "#") return !(tokens[i + 1] && !tokens[i + 1].space && /^[>\-=]/.test(tokens[i + 1].v));
      return tk.type === "word" && tk.v.charAt(0) === "#" && sql.indexOf("`") >= 0;
    });
  }

  // spaceable reports whether a token written right after the previous one may
  // still get a space between them for reading: around a lone "=" (never part
  // of >=, != or =-) and between ")" and a word.
  function spaceable(tokens, i) {
    var a = tokens[i - 1], b = tokens[i], op = function (tk) { return !!tk && tk.type === "op" && !/^[(),;.]$/.test(tk.v); };
    if (a.v === ")" && b.type === "word") return true;
    if (b.v === "=") return !op(a) && !op(tokens[i + 1]);
    if (a.v === "=") return !op(b) && !op(tokens[i - 2]);
    if (b.v === "(") return a.type === "id" || (a.type === "word" && !!SQL_KW[a.v.toLowerCase()]);
    return a.type === "id" && b.type === "word";
  }

  // Clauses whose items go one per line when the list is long.
  var SQL_LIST = { select: 1, set: 1, group: 1, order: 1, returning: 1, output: 1 };
  var SQL_LEAD = { by: 1, distinct: 1, all: 1, top: 1 };

  // longList reports whether the clause starting at i lists several items or
  // runs long: it counts the commas outside parentheses up to the next clause.
  function longList(tokens, i) {
    var depth = 0, commas = 0, size = 0;
    for (var j = i + 1; j < tokens.length; j++) {
      var tk = tokens[j];
      if (tk.v === "(") depth++;
      else if (tk.v === ")" && depth-- === 0) break;
      if (depth === 0) {
        if (tk.v === ";" || (tk.type === "word" && SQL_BREAK[tk.v.toLowerCase()] && !isCall(tokens, j))) break;
        if (tk.v === ",") commas++;
      }
      size += tk.v.length + 1;
    }
    return commas >= 1 && (commas >= 3 || size > 60);
  }

  // formatSQL returns the statement as [class, text] pieces.
  function formatSQL(sql) {
    if (sql.length > 20000) return [["", sql]];
    var tokens = sqlTokens(sql), parts = [];
    if (unsafeSQL(sql, tokens)) return [["", sql]];
    var level = 0, subs = [], clause = "", between = false;
    var lists = {}, lead = false; // lists[depth]: the clause at that depth lists one item per line
    tokens.forEach(function (tk, i) {
      var prev = tokens[i - 1], next = tokens[i + 1];
      // After a dot it is a column (t.order), whatever its name is.
      var low = tk.type === "word" && !(prev && prev.v === ".") ? tk.v.toLowerCase() : "";
      var prevLow = prev && prev.type === "word" ? prev.v.toLowerCase() : "";
      var nextLow = next && next.type === "word" ? next.v.toLowerCase() : "";
      var inline = subs.length > 0 && !subs[subs.length - 1]; // inside parentheses that are not a subquery
      var call = isCall(tokens, i);
      var cls = tk.type === "word" ? (call ? "s-fn" : SQL_KW[low] ? "s-kw" : "") : "s-" + tk.type;
      var sep = tk.space || (prev && (prev.v === "," || spaceable(tokens, i))) ? " " : "";
      if (!prev) sep = "";
      else if (prev.type === "com" && prev.v.indexOf("--") === 0) sep = "\n" + "  ".repeat(level);
      else if (/^[,;)]$/.test(tk.v) || prev.v === "(") sep = "";
      else if (tk.v === "(" && isCall(tokens, i - 1)) sep = "";

      var closed = tk.v === ")" && subs.length ? subs.pop() : null;
      if (closed) { // the end of a subquery: back to the clause around it
        delete lists[subs.length + 1];
        level -= closed.inc;
        clause = closed.clause;
        sep = "\n" + "  ".repeat(level + closed.inc - 1);
      }
      if (prev && prev.v === "," && !inline && lists[subs.length]) sep = "\n" + "  ".repeat(level + 1);
      var brk = !inline && !!SQL_BREAK[low];
      if (low === "from" && prevLow === "delete") brk = false;
      if (low === "join" && SQL_JOIN[prevLow]) brk = false;
      if (SQL_JOIN[low] && nextLow !== "join" && nextLow !== "outer") brk = false; // LEFT(...) and friends
      if (brk) {
        if (prev) sep = "\n" + "  ".repeat(level);
        clause = low;
        lists[subs.length] = !!SQL_LIST[low] && longList(tokens, i);
        lead = lists[subs.length];
      } else if (lead && !inline && !SQL_LEAD[low] && prevLow !== "top") {
        sep = "\n" + "  ".repeat(level + 1); // the first item of a long list
        lead = false;
      }
      if (low === "between") between = true;
      if (prev && !inline && (low === "and" || low === "or")) {
        if (between && low === "and") between = false;
        else if (SQL_COND[clause]) sep = "\n" + "  ".repeat(level + 1);
      }
      if (sep) parts.push(["", sep]);
      parts.push([cls, tk.v]);
      if (tk.v === "(") {
        // A subquery is indented one step past the line that opens it: two
        // when it is an item of a long list, which is itself indented.
        var sub = (nextLow === "select" || nextLow === "with") && { inc: lists[subs.length] ? 2 : 1, clause: clause };
        subs.push(sub);
        if (sub) level += sub.inc;
      }
    });
    return parts;
  }

  function sqlView(sql) {
    var frag = doc.createDocumentFragment(), text = "";
    formatSQL(String(sql || "")).forEach(function (p) {
      text += p[1];
      frag.appendChild(p[0] ? el("span", p[0], p[1]) : doc.createTextNode(p[1]));
    });
    return { nodes: frag, text: text };
  }

  // ── SQL with its values ──
  // The trace keeps every argument as text (Go's fmt.Sprint), so the literal
  // is inferred: numbers bare, nil as NULL, Go times as ISO 8601, booleans as
  // the dialect writes them, and the rest quoted with quotes doubled. It is a
  // copy for reading and running by hand, never sent anywhere.
  function sqlLiteral(v, mssql, mysql) {
    v = String(v);
    if (mysql) v = v.replace(/\\/g, "\\\\"); // a backslash escapes the character after it
    if (/^-?(0|[1-9]\d*)(\.\d+)?$/.test(v)) return v; // "007" is text: it keeps its zeros
    if (/^(<nil>|nil|null)$/i.test(v)) return "NULL";
    if (/^(true|false)$/.test(v)) return mssql ? (v === "true" ? "1" : "0") : v.toUpperCase();
    // 2026-12-13 10:04:05.123456789 -0300 -03 m=+0.000012 → '2026-12-13T10:04:05.123456-03:00'
    var tm = /^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2}:\d{2})(\.\d+)? ([+-]\d{2})(\d{2})(?: [A-Za-z0-9+-]+)?(?: m=[+-][\d.]+)?$/.exec(v);
    if (tm) return "'" + tm[1] + "T" + tm[2] + (tm[3] ? tm[3].slice(0, 7) : "") + tm[4] + ":" + tm[5] + "'";
    return (mssql && /[^\x00-\x7f]/.test(v) ? "N" : "") + "'" + v.replace(/'/g, "''") + "'";
  }

  // sqlWithValues puts the arguments in place of the placeholders of the
  // formatted statement: @p1 (SQL Server), $1 (PostgreSQL) or ? (MySQL,
  // SQLite), in order. Placeholders inside strings and comments are tokens of
  // their own, so they are left alone.
  function sqlWithValues(sql, args) {
    var parts = formatSQL(String(sql || "")), seq = 0;
    // A statement too long or too particular to format has no tokens of its own.
    if (parts.length === 1 && parts[0][0] === "") parts = sqlPieces(String(sql || ""));
    var mssql = parts.some(function (p) { return p[0] === "s-param" && /^@p\d+$/i.test(p[1]); });
    // With numbered placeholders, "?" is an operator (PostgreSQL's jsonb).
    var numbered = mssql || parts.some(function (p) { return p[0] === "s-param" && /^\$\d+$/.test(p[1]); });
    return parts.map(function (p) {
      if (p[0] !== "s-param") return p[1];
      var m = /^(?:@p|\$)(\d+)$/i.exec(p[1]);
      if (!m && (numbered || p[1] !== "?")) return p[1];
      var i = m ? Number(m[1]) - 1 : seq++;
      return i >= 0 && i < args.length ? sqlLiteral(args[i], mssql, !numbered) : p[1];
    }).join("");
  }

  // sqlPieces splits a statement into [class, text] without formatting it.
  function sqlPieces(sql) {
    var out = [], at = 0;
    sqlTokens(sql).forEach(function (tk) {
      var i = sql.indexOf(tk.v, at);
      if (i > at) out.push(["", sql.slice(at, i)]);
      out.push(["s-" + tk.type, tk.v]);
      at = i + tk.v.length;
    });
    out.push(["", sql.slice(at)]);
    return out;
  }

  function sqlStatement(q, n) {
    var li = el("li", "sql-item" + (q.error ? " is-err" : ""));
    var bar = el("div", "sql-head");
    var op = String(q.operation || "sql").toLowerCase().replace(/[^a-z]/g, "") || "sql";
    bar.appendChild(el("span", "sql-op sql-op-" + op, op.toUpperCase()));
    bar.appendChild(el("span", "sql-n", "#" + (n + 1)));
    var info = el("span", "res-meta sql-meta");
    info.appendChild(doc.createTextNode(tn("rows", q.rows) + " · "));
    info.appendChild(icon("clock"));
    info.appendChild(doc.createTextNode(ms(q.duration_ns)));
    // Rows, time and the copy buttons stay together on the right, even when
    // the head wraps on a narrow screen.
    var end = el("span", "sql-end");
    end.appendChild(info);
    var view = sqlView(q.sql);
    var cp = el("button", "icon-btn icon-btn-sm");
    cp.type = "button";
    cp.setAttribute("aria-label", t("copy"));
    cp.title = t("copy");
    cp.appendChild(icon("copy"));
    cp.addEventListener("click", function () { copy(view.text, cp); });
    if (q.args && q.args.length) {
      // The same statement with the arguments in place, ready to run by hand.
      var cv = el("button", "btn btn-ghost sql-copy-values");
      cv.type = "button";
      cv.title = t("copyValues");
      cv.setAttribute("aria-label", t("copyValues"));
      cv.appendChild(icon("copy"));
      cv.appendChild(el("span", null, t("withValues")));
      cv.addEventListener("click", function () { copy(sqlWithValues(q.sql, q.args), cv, t("copiedValues")); });
    }
    var actions = el("span", "sql-actions");
    if (cv) actions.appendChild(cv);
    actions.appendChild(cp);
    end.appendChild(actions);
    bar.appendChild(end);
    li.appendChild(bar);

    var code = el("pre", "sql-code");
    code.setAttribute("tabindex", "0");
    code.appendChild(view.nodes);
    li.appendChild(code);

    if (q.args && q.args.length) {
      var args = el("div", "sql-args");
      args.appendChild(el("span", "sql-args-k", t("args")));
      q.args.forEach(function (a, i) {
        var v = String(a);
        var chip = el("span", "sql-arg");
        chip.appendChild(el("span", "sql-arg-i", String(i + 1)));
        var kind = /^-?\d+(\.\d+)?$/.test(v) ? "s-num" : /^(true|false|null|nil|<nil>)$/i.test(v) ? "s-kw" : "s-str";
        chip.appendChild(el("code", "sql-arg-v " + kind, v));
        args.appendChild(chip);
      });
      li.appendChild(args);
    }
    if (q.error) {
      var err = el("p", "sql-err");
      err.appendChild(icon("alert"));
      err.appendChild(el("span", null, q.error));
      li.appendChild(err);
    }
    var rows = sqlResult(q);
    if (rows) li.appendChild(rows);
    return li;
  }

  // Must match trace.Redacted: the value shown for credential-like columns.
  var REDACTED = "••••••";

  // ───────────────────────────── numbered pages ─────────────────────────────

  // A pager shows previous, the first and last pages, those around the
  // current one ("…" for the runs left out) and next; a narrow screen gets
  // fewer numbers. Long lists and SQL results use it.
  var narrow = window.matchMedia("(max-width: 39.999rem)");
  var pagers = [];

  // pageNumbers lists the pages to show, null for a run left out. The number
  // of slots stays the same from page to page, so the buttons do not jump,
  // and a gap always stands for two pages or more.
  function pageNumbers(page, pages, around) {
    var slots = around * 2 + 5, out = [], p;
    if (pages <= slots) {
      for (p = 0; p < pages; p++) out.push(p);
      return out;
    }
    var lo = page - around, hi = page + around;
    if (page <= around + 2) { lo = 1; hi = slots - 3; }
    else if (page >= pages - around - 3) { lo = pages - slots + 2; hi = pages - 2; }
    out.push(0);
    if (lo > 1) out.push(null);
    for (p = lo; p <= hi; p++) out.push(p);
    if (hi < pages - 2) out.push(null);
    out.push(pages - 1);
    return out;
  }

  function pageButton(name, label) {
    var b = el("button", "icon-btn icon-btn-sm");
    b.type = "button";
    b.title = label;
    b.setAttribute("aria-label", label);
    b.appendChild(icon(name));
    return b;
  }

  // pageControls builds the buttons of a pager; go(page) turns to a page and
  // draws it again with draw(page, pages).
  function pageControls(go) {
    var c = { box: el("span", "pager-btns"), nums: el("ol", "pager-nums"), page: 0, pages: 1 };
    c.prev = pageButton("arrow-left", t("prevPage"));
    c.next = pageButton("arrow-right", t("nextPage"));
    c.prev.addEventListener("click", function () { go(c.page - 1); });
    c.next.addEventListener("click", function () { go(c.page + 1); });
    c.nums.addEventListener("click", function (e) {
      var b = e.target instanceof Element ? e.target.closest("button[data-page]") : null;
      if (b && b.getAttribute("aria-current") !== "page") go(Number(b.getAttribute("data-page")));
    });
    [c.prev, c.nums, c.next].forEach(function (n) { c.box.appendChild(n); });
    c.draw = function (page, pages) {
      c.page = page;
      c.pages = pages;
      c.prev.disabled = page <= 0;
      c.next.disabled = page >= pages - 1;
      c.box.hidden = pages < 2;
      var had = c.nums.contains(doc.activeElement);
      c.nums.textContent = "";
      if (pages < 2) return;
      pageNumbers(page, pages, narrow.matches ? 1 : 2).forEach(function (p) {
        var li = el("li");
        if (p === null) {
          li.className = "pager-gap";
          li.setAttribute("aria-hidden", "true");
          li.textContent = "…";
        } else {
          var b = el("button", "pager-num", String(p + 1));
          b.type = "button";
          b.setAttribute("data-page", String(p));
          b.setAttribute("aria-label", t("page", p + 1));
          if (p === page) b.setAttribute("aria-current", "page");
          li.appendChild(b);
        }
        c.nums.appendChild(li);
      });
      // A number pressed is drawn again: the focus stays on the current page.
      if (had) {
        var cur = $('[aria-current="page"]', c.nums);
        if (cur) cur.focus();
      }
    };
    prunePagers();
    pagers.push(c);
    return c;
  }

  // prunePagers lets go of the pagers that were on the page and left it. One
  // still being built (an SQL result not yet shown) is kept.
  function prunePagers() {
    pagers = pagers.filter(function (o) {
      if (o.box.isConnected) o.was = true;
      return o.box.isConnected || !o.was;
    });
  }

  // sizeSelect lets the reader choose how many items a page shows: the
  // usual sizes up to the first that shows them all, and the list's own.
  function sizeSelect(own, current, total, onChange) {
    var sizes = [10, 25, 50, 100].concat(own).sort(function (a, b) { return a - b; })
      .filter(function (n, i, all) { return all.indexOf(n) === i && (n === own || i === 0 || all[i - 1] < total); });
    if (sizes.length < 2) return null;
    var label = el("label", "pager-size");
    label.appendChild(el("span", null, t("perPage")));
    var select = el("select");
    sizes.forEach(function (n) {
      var o = el("option", null, String(n));
      o.value = String(n);
      o.selected = n === current;
      select.appendChild(o);
    });
    select.addEventListener("change", function () { onChange(Number(select.value)); });
    label.appendChild(select);
    return label;
  }

  // sqlResult renders the rows a SELECT returned (a sample kept by the trace)
  // as a table with a filter and pages, or null when none were recorded.
  var RESULT_PAGE = 20;
  function sqlResult(q) {
    var r = q && q.result;
    if (!r || !Array.isArray(r.columns) || !r.columns.length) return null;
    var cols = r.columns.map(String);
    var rows = Array.isArray(r.rows) ? r.rows.filter(Array.isArray) : [];
    var box = el("section", "sql-result");
    // The result sits in the response's live region: filtering and paging
    // must not be read out row by row.
    box.setAttribute("aria-live", "off");
    var head = el("div", "sql-result-head");
    head.appendChild(icon("table"));
    head.appendChild(el("span", "sql-result-title", t("result")));
    var meta = el("span", "res-meta sql-result-meta");
    head.appendChild(meta);
    box.appendChild(head);
    var total = !rows.length ? t("noRows") : r.truncated ? t("resultFirst", rows.length) : tn("rows", rows.length);
    meta.textContent = total;
    if (!rows.length) return box;

    var tools = el("span", "sql-result-tools");
    var search = null;
    if (rows.length > 5) {
      var field = el("label", "sql-result-search");
      field.appendChild(icon("search"));
      search = el("input");
      search.type = "search";
      search.placeholder = t("filterRows");
      search.setAttribute("aria-label", t("filterRows"));
      search.setAttribute("autocomplete", "off");
      search.setAttribute("spellcheck", "false");
      field.appendChild(search);
      tools.appendChild(field);
    }
    var cp = el("button", "icon-btn icon-btn-sm");
    cp.type = "button";
    cp.title = t("copyTable");
    cp.setAttribute("aria-label", t("copyTable"));
    cp.appendChild(icon("copy"));
    tools.appendChild(cp);
    head.appendChild(tools);

    var scroll = el("div", "sql-result-scroll");
    scroll.setAttribute("tabindex", "0");
    scroll.setAttribute("role", "region");
    scroll.setAttribute("aria-label", t("result"));
    var table = el("table", "sql-table");
    var tr = el("tr");
    tr.appendChild(el("th", "is-n", "#"));
    cols.forEach(function (c) {
      var th = el("th", null, c);
      th.setAttribute("scope", "col");
      tr.appendChild(th);
    });
    // A last, empty column takes the spare width, so few columns stay together.
    tr.appendChild(el("th", "sql-fill"));
    var thead = el("thead");
    thead.appendChild(tr);
    table.appendChild(thead);
    var tbody = el("tbody");
    table.appendChild(tbody);
    scroll.appendChild(table);
    box.appendChild(scroll);

    var pager = el("div", "sql-pager");
    var status = el("span", "sql-pager-status");
    status.setAttribute("role", "status");
    var size = RESULT_PAGE;
    var pages = pageControls(go);
    pager.appendChild(status);
    pager.appendChild(pages.box);
    var sizes = sizeSelect(RESULT_PAGE, size, rows.length, function (n) {
      var firstRow = page * size; // the first row shown stays in view
      size = n;
      go(Math.floor(firstRow / size));
    });
    if (sizes) pager.appendChild(sizes);
    box.appendChild(pager);

    // Search text of every row, folded once (case and accents ignored).
    var hay = rows.map(function (row) {
      return fold(cols.map(function (c, j) { return row[j] == null ? "null" : String(row[j]); }).join("\u0001"));
    });
    var view = rows.map(function (row, i) { return i; }), page = 0, term = "";

    function cell(v) {
      if (v == null) return el("td", "is-null", "NULL");
      if (v === REDACTED) {
        var hidden = el("td", "is-hidden");
        hidden.appendChild(icon("lock"));
        hidden.appendChild(doc.createTextNode(v));
        hidden.title = t("redacted");
        return hidden;
      }
      v = String(v);
      var td = el("td", /^-?\d+(\.\d+)?([eE][+-]?\d+)?$/.test(v) ? "is-num" : null);
      if (v.length > 32) td.title = v;
      // Mark the match when it can be found as typed (accents differ otherwise).
      var at = term ? v.toLowerCase().indexOf(term) : -1;
      if (at < 0) td.textContent = v;
      else {
        td.appendChild(doc.createTextNode(v.slice(0, at)));
        td.appendChild(el("mark", "sql-hit", v.slice(at, at + term.length)));
        td.appendChild(doc.createTextNode(v.slice(at + term.length)));
      }
      return td;
    }

    function render() {
      var count = Math.max(1, Math.ceil(view.length / size));
      page = Math.max(0, Math.min(page, count - 1));
      var from = page * size, to = Math.min(view.length, from + size);
      tbody.textContent = "";
      for (var k = from; k < to; k++) {
        var i = view[k], line = el("tr");
        line.appendChild(el("td", "is-n", String(i + 1)));
        for (var j = 0; j < cols.length; j++) line.appendChild(cell(rows[i][j]));
        line.appendChild(el("td", "sql-fill"));
        tbody.appendChild(line);
      }
      if (!view.length) {
        var none = el("td", "sql-none", t("noMatch"));
        none.colSpan = cols.length + 2;
        var empty = el("tr");
        empty.appendChild(none);
        tbody.appendChild(empty);
      }
      meta.textContent = term ? tn("matches", view.length) + " · " + total : total;
      // A reader who chose a bigger page keeps the choice to go back.
      pager.hidden = view.length <= Math.min(size, RESULT_PAGE);
      status.textContent = view.length ? (from + 1) + "–" + to + " " + t("of") + " " + view.length : "";
      pages.draw(page, count);
    }
    function go(p) {
      page = p;
      render();
      scroll.scrollTop = 0;
      var a = doc.activeElement;
      if (a && a.disabled) (page === 0 ? pages.next : pages.prev).focus();
    }
    if (search) {
      search.addEventListener("input", function () {
        term = search.value.trim().toLowerCase();
        var f = fold(term);
        view = [];
        hay.forEach(function (h, i) { if (!f || h.indexOf(f) >= 0) view.push(i); });
        go(0);
      });
      search.addEventListener("keydown", function (e) {
        if (e.key === "Escape" && search.value) {
          e.preventDefault();
          e.stopPropagation(); // clear the filter, keep the modal open
          search.value = "";
          search.dispatchEvent(new Event("input"));
        }
      });
    }
    cp.addEventListener("click", function () {
      // Tab-separated text pastes into a spreadsheet as cells; a filter
      // copies only the rows it keeps.
      var line = function (cells) {
        return cells.map(function (c) { return c == null ? "" : String(c).replace(/[\t\r\n]+/g, " "); }).join("\t");
      };
      copy([line(cols)].concat(view.map(function (i) { return line(rows[i]); })).join("\n"), cp, t("copiedTable"));
    });
    render();
    return box;
  }

  // ───────────────────────────── try-it console ─────────────────────────────

  var apiKey = ""; // memory only; survives in-app navigation, never stored
  var apiToken = ""; // the same for access tokens

  function jsonNodes(text) {
    var frag = doc.createDocumentFragment();
    if (text.length > 300000) { frag.appendChild(doc.createTextNode(text)); return frag; }
    var re = /("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false)\b|\b(null)\b|(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)/g;
    var last = 0, m;
    while ((m = re.exec(text))) {
      if (m.index > last) frag.appendChild(doc.createTextNode(text.slice(last, m.index)));
      if (m[1]) {
        frag.appendChild(el("span", m[2] ? "j-key" : "j-str", m[1]));
        if (m[2]) frag.appendChild(doc.createTextNode(m[2]));
      } else if (m[3]) frag.appendChild(el("span", "j-bool", m[3]));
      else if (m[4]) frag.appendChild(el("span", "j-null", m[4]));
      else frag.appendChild(el("span", "j-num", m[5]));
      last = re.lastIndex;
    }
    if (last < text.length) frag.appendChild(doc.createTextNode(text.slice(last)));
    return frag;
  }

  function pretty(text) {
    try { JSON.parse(text); } catch (e) { return { text: text, json: false }; }
    return { text: reindent(text, "  "), json: true };
  }

  // reindent lays out valid JSON with the given indent ("" for one line). It
  // works on the text, not on parsed values, so numbers keep every digit.
  function reindent(text, indent) {
    var out = [], depth = 0, i = 0, n = text.length;
    var pad = function (d) { return indent ? "\n" + new Array(d + 1).join(indent) : ""; };
    while (i < n) {
      var c = text.charAt(i);
      if (c === '"') {
        var j = i + 1;
        while (j < n && text.charAt(j) !== '"') j += text.charAt(j) === "\\" ? 2 : 1;
        out.push(text.slice(i, j + 1));
        i = j + 1;
        continue;
      }
      i++;
      if (c === " " || c === "\t" || c === "\n" || c === "\r") continue;
      if (c === "{" || c === "[") {
        var k = i;
        while (k < n && /[ \t\n\r]/.test(text.charAt(k))) k++;
        if (text.charAt(k) === (c === "{" ? "}" : "]")) { out.push(c + text.charAt(k)); i = k + 1; continue; }
        depth++;
        out.push(c + pad(depth));
      } else if (c === "}" || c === "]") {
        depth--;
        out.push(pad(depth) + c);
      } else if (c === ",") out.push("," + pad(depth));
      else if (c === ":") out.push(indent ? ": " : ":");
      else out.push(c);
    }
    return out.join("");
  }

  // errorOffset finds where JSON.parse stopped, from its message (engines
  // report a position, or a line and column), or -1.
  function errorOffset(message, text) {
    var m = /position (\d+)/.exec(message);
    if (m) return Number(m[1]);
    m = /line (\d+) column (\d+)/.exec(message);
    if (!m) return -1;
    var line = Number(m[1]), at = 0;
    while (--line > 0) {
      at = text.indexOf("\n", at) + 1;
      if (at === 0) return -1;
    }
    return at + Number(m[2]) - 1;
  }

  // ───────────────────────────── JSON body editor ─────────────────────────────

  // jsonEditor turns the body textarea into a small JSON editor. The textarea
  // stays the real control (undo, IME, autofill, screen readers); a coloured
  // copy of its text is painted exactly underneath and kept in sync.
  function jsonEditor(area, invalid) {
    var box = el("div", "json-ed");
    var bar = el("div", "json-ed-bar");
    bar.setAttribute("role", "toolbar");
    bar.setAttribute("aria-label", t("bodyTools"));
    bar.setAttribute("aria-controls", area.id);
    var stage = el("div", "json-ed-stage");
    var paint = el("pre", "json-ed-paint");
    paint.setAttribute("aria-hidden", "true");
    area.parentNode.insertBefore(box, area);
    stage.appendChild(paint);
    stage.appendChild(area);
    box.appendChild(bar);
    box.appendChild(stage);
    area.classList.add("json-ed-input");
    var errAt = -1, example = area.defaultValue;

    function tool(name, label, title, fn) {
      var b = el("button", "btn btn-ghost json-ed-btn");
      b.type = "button";
      b.title = title;
      b.appendChild(icon(name));
      b.appendChild(el("span", null, label));
      b.addEventListener("click", function () { fn(b); });
      bar.appendChild(b);
      return b;
    }
    // insert replaces a range through the editing commands, so Ctrl+Z undoes it.
    function insert(text, start, end) {
      area.focus();
      if (start != null) area.setSelectionRange(start, end);
      var ok = false;
      try { ok = doc.execCommand("insertText", false, text); } catch (e) { ok = false; }
      if (!ok) {
        area.setRangeText(text, area.selectionStart, area.selectionEnd, "end");
        area.dispatchEvent(new Event("input", { bubbles: true }));
      }
    }
    function rewrite(indent) {
      var v = area.value;
      if (!v.trim()) return;
      try { JSON.parse(v); } catch (e) { invalid(); area.focus(); return; }
      var out = reindent(v, indent);
      if (out !== v) insert(out, 0, v.length);
    }

    var fmt = tool("braces", t("format"), t("formatTitle"), function () { rewrite("  "); });
    var min = tool("shrink", t("compact"), t("compactTitle"), function () { rewrite(""); });
    var reset = example.trim() ? tool("rotate", t("example"), t("exampleTitle"), function () {
      insert(example, 0, area.value.length);
    }) : null;
    var cp = tool("copy", t("copy"), t("copyBody"), function (b) { copy(area.value, b); });
    var info = el("span", "json-ed-info");
    bar.appendChild(info);

    function sync() {
      paint.scrollTop = area.scrollTop;
      paint.scrollLeft = area.scrollLeft;
    }
    function render() {
      var v = area.value, empty = !v.trim();
      fmt.disabled = min.disabled = cp.disabled = empty;
      if (reset) reset.disabled = v === example;
      var lines = v ? v.split("\n").length : 0;
      info.textContent = tn("lines", lines);
      paint.textContent = "";
      // Very large bodies are left plain: painting them on every key would lag.
      box.classList.toggle("is-plain", v.length > 100000);
      if (v.length > 100000) return;
      if (errAt >= 0 && errAt <= v.length) {
        var at = Math.min(errAt, v.length);
        var ch = v.charAt(at);
        paint.appendChild(jsonNodes(v.slice(0, at)));
        var mark = el("span", "j-err", ch && ch !== "\n" ? ch : " ");
        paint.appendChild(mark);
        paint.appendChild(jsonNodes(v.slice(ch && ch !== "\n" ? at + 1 : at)));
      } else paint.appendChild(jsonNodes(v));
      // A final newline needs a line of its own, plus room for the last one.
      paint.appendChild(doc.createTextNode("\n\n"));
      sync();
    }

    area.addEventListener("scroll", sync);
    area.addEventListener("input", function () { errAt = -1; render(); });
    area.addEventListener("keydown", function (e) {
      if (e.isComposing || e.defaultPrevented) return;
      if (e.key === "F" && e.shiftKey && e.altKey && !e.ctrlKey && !e.metaKey) {
        e.preventDefault();
        rewrite("  ");
        return;
      }
      if (e.key !== "Enter" || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
      // Enter keeps the indentation, and opens a block after { or [.
      var v = area.value, a = area.selectionStart, b = area.selectionEnd;
      var start = v.lastIndexOf("\n", a - 1) + 1;
      var lead = /^[ \t]*/.exec(v.slice(start, a))[0];
      var before = v.slice(start, a).replace(/\s+$/, "").slice(-1);
      var after = v.slice(b).replace(/^[ \t]+/, "").charAt(0);
      e.preventDefault();
      if (before === "{" || before === "[") {
        var inner = "\n" + lead + "  ";
        var close = (before === "{" && after === "}") || (before === "[" && after === "]");
        insert(inner + (close ? "\n" + lead : ""), a, b);
        if (close) area.setSelectionRange(a + inner.length, a + inner.length);
      } else insert("\n" + lead, a, b);
    });
    render();
    return {
      // mark underlines where the JSON stops being valid (-1 clears it).
      mark: function (at) {
        if (at === errAt) return;
        errAt = at;
        render();
      }
    };
  }

  function ms(ns) {
    var v = ns / 1e6;
    return (v < 10 ? v.toFixed(2) : v < 100 ? v.toFixed(1) : String(Math.round(v))) + " ms";
  }

  function mountConsole(scope) {
    var form = $("#console", scope), dataEl = $("#console-data", scope), out = $("#result", scope);
    if (!form || !dataEl || !out) return;
    var ep;
    try { ep = JSON.parse(dataEl.textContent); } catch (e) { return; }
    var urlOut = $("#console-url", form);
    var key = $("#api-key", form);
    var tokenEl = $("#api-token", form);
    var schemes = String(ep.security || "").split(" ");
    var usesKey = schemes.indexOf("apikey") >= 0, usesBearer = schemes.indexOf("bearer") >= 0;
    var scopes = Array.isArray(ep.scopes) ? ep.scopes : [];
    var anyScopes = Array.isArray(ep.anyScopes) ? ep.anyScopes : [];
    var body = $("#body", form);
    var hint = $("[data-json-hint]", form);
    var hintText = hint ? hint.textContent : "";
    var timer = 0;
    var editor = body ? jsonEditor(body, function () { clearTimeout(timer); checkBody(); }) : null;
    // An endpoint that takes a file as its body (dovela.Upload): the file and
    // the media type to send it with, which starts as the file's own when the
    // endpoint accepts it. The docs take requests of up to 1 MiB, which holds
    // a file of 700 KiB in base64.
    var uploadEl = $("#upload", form), uploadType = $("#upload-type", form);
    var accepted = Array.isArray(ep.upload) ? ep.upload : [];
    var maxUpload = 700 * 1024;
    if (uploadEl) uploadEl.addEventListener("change", function () {
      var f = uploadEl.files && uploadEl.files[0];
      uploadEl.removeAttribute("aria-invalid");
      if (f && uploadType && accepted.indexOf(f.type) >= 0) uploadType.value = f.type;
    });

    if (key && apiKey) key.value = apiKey;
    if (tokenEl && apiToken) tokenEl.value = apiToken;
    // The caller that Simulate runs as. The page has these fields only for a
    // reader who may choose one; the server checks it again.
    var asSubject = $("#as-subject", form), asScopes = $("#as-scopes", form), asClaims = $("#as-claims", form);

    // authNote explains what the endpoint needs to authenticate.
    function authNote() {
      var s = usesKey && usesBearer ? t("authEither", ep.header) : usesBearer ? t("authBearer") : t("authHeader", ep.header);
      if (scopes.length) s += " " + t("authScopes", scopes.join(" "));
      if (anyScopes.length) s += " " + t("authAnyScopes", anyScopes.join(" "));
      return s;
    }

    function collect() {
      var req = { path: {}, query: {}, headers: {} }, missing = [];
      $$("input[data-in]", form).forEach(function (input) {
        var where = input.getAttribute("data-in"), name = input.getAttribute("data-name"), v = input.value.trim();
        input.removeAttribute("aria-invalid");
        if (!v) {
          if (where === "path") { missing.push(name); input.setAttribute("aria-invalid", "true"); }
          return;
        }
        if (where === "path") req.path[name] = v;
        else if (where === "query") req.query[name] = v;
        // A cookie field: the docs server builds the Cookie header from the
        // declared names. The value is read here and kept nowhere.
        else if (where === "cookie") (req.cookies || (req.cookies = {}))[name] = v;
        else req.headers[name] = v;
      });
      if (body && body.value.trim()) {
        // The text is sent as it was typed: parsing it would round big numbers.
        try { JSON.parse(body.value); req.body = body.value.trim(); }
        catch (e) { body.setAttribute("aria-invalid", "true"); return { error: t("badJSON", e.message) }; }
      }
      if (missing.length) return { error: t("fillPath", missing.join(", ")) };
      return { req: req };
    }

    function buildURL(req) {
      var path = ep.path.replace(/\{\$\}$/, "");
      Object.keys(req.path).forEach(function (k) {
        path = path.replace("{" + k + "...}", req.path[k].split("/").map(encodeURIComponent).join("/"));
        path = path.replace("{" + k + "}", encodeURIComponent(req.path[k]));
      });
      var qs = new URLSearchParams();
      Object.keys(req.query).forEach(function (k) { qs.append(k, req.query[k]); });
      var s = qs.toString();
      return path + (s ? "?" + s : "");
    }

    // The address bar above the form shows the URL as it is being filled in.
    function liveURL() {
      if (!urlOut) return;
      var values = {}, query = new URLSearchParams();
      $$("input[data-in]", form).forEach(function (input) {
        var v = input.value.trim(), where = input.getAttribute("data-in");
        if (!v) return;
        if (where === "path") values[input.getAttribute("data-name")] = v;
        else if (where === "query") query.append(input.getAttribute("data-name"), v);
      });
      urlOut.textContent = "";
      var path = ep.path.replace(/\{\$\}$/, "");
      var re = /\{([^}]+?)(\.\.\.)?\}/g, last = 0, m;
      while ((m = re.exec(path))) {
        urlOut.appendChild(doc.createTextNode(path.slice(last, m.index)));
        var v = values[m[1]];
        if (v != null) urlOut.appendChild(el("span", "pv", m[2] ? v.split("/").map(encodeURIComponent).join("/") : encodeURIComponent(v)));
        else urlOut.appendChild(el("span", "pp", m[0]));
        last = re.lastIndex;
      }
      urlOut.appendChild(doc.createTextNode(path.slice(last)));
      var qs = query.toString();
      if (qs) urlOut.appendChild(el("span", "q", "?" + qs));
    }

    function checkBody() {
      if (!body || !hint) return;
      body.removeAttribute("aria-invalid");
      hint.classList.remove("is-ok", "is-err");
      var v = body.value;
      if (!v.trim()) {
        hint.textContent = hintText;
        if (editor) editor.mark(-1);
        return;
      }
      try {
        JSON.parse(v);
        hint.textContent = t("jsonOK");
        hint.classList.add("is-ok");
        if (editor) editor.mark(-1);
      } catch (e) {
        hint.textContent = t("badJSON", e.message);
        hint.classList.add("is-err");
        body.setAttribute("aria-invalid", "true");
        if (editor) editor.mark(errorOffset(String(e.message), v));
      }
    }

    function busy(button, on, label) {
      out.setAttribute("aria-busy", on ? "true" : "false");
      // Buttons the reader has no role for stay disabled; the server refuses them too.
      $$("button:not([data-denied])", form).forEach(function (b) { b.disabled = on; });
      if (!button) return;
      if (on) {
        button.setAttribute("aria-busy", "true");
        button.dataset.label = button.lastChild.textContent;
        button.lastChild.textContent = label;
      } else {
        button.removeAttribute("aria-busy");
        if (button.dataset.label) button.lastChild.textContent = button.dataset.label;
      }
    }

    function showError(msg) {
      out.textContent = "";
      var p = el("p", "res-error res");
      p.appendChild(icon("alert"));
      p.appendChild(el("span", null, msg));
      out.appendChild(p);
    }

    function head(status, text, extra) {
      var h = el("div", "res-head");
      h.appendChild(el("span", "status s" + Math.floor(status / 100) + "xx", String(status)));
      h.appendChild(el("span", "res-url", text));
      if (extra) h.appendChild(extra);
      return h;
    }

    function meta(text, iconName) {
      var m = el("span", "res-meta");
      if (iconName) m.appendChild(icon(iconName));
      m.appendChild(doc.createTextNode(text));
      return m;
    }

    // tabs builds a tab bar over pairs of [label, panel]; the first is shown.
    // Arrow keys, Home and End move between tabs, as the ARIA pattern asks.
    function tabs(pairs, cls) {
      var bar = el("div", "res-tabs" + (cls ? " " + cls : ""));
      bar.setAttribute("role", "tablist");
      var buttons = pairs.map(function (pair, i) {
        var b = el("button");
        b.type = "button";
        b.setAttribute("role", "tab");
        if (typeof pair[0] === "string") b.textContent = pair[0];
        else b.appendChild(pair[0]);
        pair[1].setAttribute("role", "tabpanel");
        b.addEventListener("click", function () { pick(i, false); });
        bar.appendChild(b);
        return b;
      });
      function pick(n, focus) {
        buttons.forEach(function (b, j) {
          b.setAttribute("aria-selected", j === n ? "true" : "false");
          b.tabIndex = j === n ? 0 : -1;
          pairs[j][1].hidden = j !== n;
        });
        if (focus) buttons[n].focus();
      }
      bar.addEventListener("keydown", function (e) {
        var i = buttons.indexOf(doc.activeElement), last = buttons.length - 1;
        if (i < 0) return;
        var n = e.key === "ArrowRight" ? i + 1 : e.key === "ArrowLeft" ? i - 1 : e.key === "Home" ? 0 : e.key === "End" ? last : null;
        if (n === null) return;
        e.preventDefault();
        pick(n > last ? 0 : n < 0 ? last : n, true);
      });
      pick(0, false);
      return bar;
    }

    // Body and Headers panels; the body gets a copy button.
    function panels(bodyText, headers) {
      var wrap = el("div");
      var bodyPanel = el("div", "res-panel");
      var shown = pretty(bodyText);
      var pre = el("pre", "res-body");
      pre.setAttribute("tabindex", "0");
      if (!bodyText) pre.textContent = t("emptyBody");
      else if (shown.json) pre.appendChild(jsonNodes(shown.text));
      else pre.textContent = shown.text;
      bodyPanel.appendChild(pre);
      if (bodyText) {
        var cp = el("button", "icon-btn icon-btn-sm");
        cp.type = "button";
        cp.setAttribute("aria-label", t("copy"));
        cp.title = t("copy");
        cp.appendChild(icon("copy"));
        cp.addEventListener("click", function () { copy(shown.text, cp); });
        bodyPanel.appendChild(cp);
      }
      var hdrPanel = el("div");
      var dl = el("dl", "hdrs");
      Object.keys(headers || {}).sort().forEach(function (k) {
        dl.appendChild(el("dt", null, k));
        dl.appendChild(el("dd", null, headers[k]));
      });
      hdrPanel.appendChild(dl);
      wrap.appendChild(tabs([[t("body"), bodyPanel], [t("headers"), hdrPanel]]));
      wrap.appendChild(bodyPanel);
      wrap.appendChild(hdrPanel);
      return wrap;
    }

    // ── executed flow ──
    // The spans of a simulation form a tree through their parent ids, and
    // every SQL statement hangs from the span that ran it. flow() draws that
    // tree between the request and the response; selecting a step opens what it
    // did (timing, attributes, error, SQL, body) in a modal.

    var ROLE_ICON = { inbound: "plug", application: "workflow", domain: "layers", outbound: "route", database: "database" };

    function flowTree(spans, queries) {
      var byId = {}, roots = [];
      spans.forEach(function (s) { byId[s.id] = { kind: "span", id: "s" + s.id, s: s, start: s.start_ns, kids: [] }; });
      spans.forEach(function (s) {
        var node = byId[s.id], up = s.parent ? byId[s.parent] : null;
        node.up = up;
        (up ? up.kids : roots).push(node);
      });
      queries.forEach(function (q, n) {
        var up = q.span ? byId[q.span] : null;
        (up ? up.kids : roots).push({ kind: "query", id: "q" + n, q: q, n: n, start: q.start_ns || (up ? up.start : 0), kids: [], up: up });
      });
      (function order(list) {
        list.sort(function (a, b) { return a.start - b.start; });
        list.forEach(function (x) { order(x.kids); });
      })(roots);
      return roots;
    }

    // A request Dovela rejected before calling the handler (unreadable body,
    // invalid input, limits) ran no application code, so it has no spans. The
    // flow shows that as one "gate" step that explains the rejection.
    function problem(data) {
      return data.body && typeof data.body === "object" && !Array.isArray(data.body) ? data.body : {};
    }

    // Nodes are spans, SQL statements, the "gate", or "step": a step of the
    // endpoint's static flow with the spans of the run laid over it.
    function layerOf(node) {
      if (node.kind === "gate") return "inbound";
      if (node.kind === "step") {
        var k = node.st.kind;
        if (k === "guard") return "guard";
        if (k === "tx_begin" || k === "tx_commit") return "tx";
        return String(node.st.layer || "application").replace(/[^a-z]/g, "");
      }
      return node.kind === "query" ? "database" : String(node.s.layer || "").replace(/[^a-z]/g, "");
    }
    function failed(node) {
      if (node.kind === "gate") return true;
      if (node.kind === "step") return node.state === "fail";
      return node.kind === "query" ? !!node.q.error : !!node.s.error;
    }
    // origin: the step where an error started, rather than where it passed through.
    function origin(node) {
      return failed(node) && !node.kids.some(failed);
    }
    function stepKick(node) {
      if (node.kind === "gate") return t("gate");
      if (node.kind === "step") return t("step." + node.st.kind);
      if (node.kind === "query") return String(node.q.operation || "sql").toUpperCase();
      var layer = layerOf(node);
      return ROLE_ICON[layer] ? t("role." + layer) : layer;
    }
    function stepName(node) {
      if (node.kind === "gate") return node.code;
      if (node.kind === "step") {
        var st = node.st;
        if (st.kind === "guard") return st.check || st.text;
        if (st.kind === "tx_commit") return st.text;
        return st.target || st.text;
      }
      if (node.kind === "span") return node.s.component;
      var q = node.q;
      if (q.tables && q.tables.length) return q.tables.join(", ");
      var s = String(q.sql || "").replace(/\s+/g, " ");
      return s.length > 48 ? s.slice(0, 47) + "…" : s;
    }
    function stepTime(node) {
      if (node.kind === "gate") return node.took;
      if (node.kind === "step") return node.node ? node.node.s.duration_ns : 0;
      return node.kind === "query" ? node.q.duration_ns : node.s.duration_ns;
    }
    function stepStart(node) {
      if (node.kind === "gate") return 0;
      if (node.kind === "step") return node.node ? node.node.s.start_ns : 0;
      return node.kind === "query" ? node.q.start_ns : node.s.start_ns;
    }

    // ── the static flow, with the run laid over it ──
    // The endpoint page carries its flow as the analyzer found it: the steps
    // in order, the checks (guards) and the errors each step can end the
    // request with. overlay matches every span to the step that names its
    // component, then reads the response to tell which exit the request took.
    // Steps that leave no span (checks, domain rules) are placed by what ran
    // around them. It returns null when the flow and the run do not fit, and
    // the plain tree of spans is drawn instead.

    var STEP_ICON = { handler: "plug", use_case: "workflow", call: "route", domain: "layers", guard: "shield", tx_begin: "lock", tx_commit: "check" };

    function exitsOf(it) {
      var list = (it.st.exits || []).slice();
      if (it.taken && list.indexOf(it.taken) < 0) list.push(it.taken);
      return list;
    }
    function exitLabel(x) { return (x.status ? x.status + " " : "") + x.code; }
    function canEnd(it, code) { return (it.st.exits || []).some(function (x) { return x.code === code; }); }
    // spanOrigin: the deepest span that failed; the SQL under it does not count.
    function spanOrigin(n) {
      return !!n.s.error && !n.kids.some(function (k) { return k.kind === "span" && k.s.error; });
    }

    function overlay(steps, roots, data, prob) {
      if (!Array.isArray(steps) || !steps.length) return null;
      var all = [];
      (function walk(list) { list.forEach(function (n) { all.push(n); walk(n.kids); }); })(roots);
      var spanNodes = all.filter(function (n) { return n.kind === "span"; });
      var items = [], byTarget = {}, matched = 0;
      steps.forEach(function (st) {
        if (!st || typeof st !== "object" || st.kind === "return") return; // the response is the end terminal
        var it = { kind: "step", st: st, i: items.length, id: "p" + items.length, node: null, extra: [], kids: [] };
        items.push(it);
        if (st.target && st.kind !== "tx_commit") (byTarget[st.target] = byTarget[st.target] || []).push(it);
      });
      if (!items.length) return null;
      // The first free step that names the span's component gets it; a call
      // repeated in a loop is drawn under its step instead.
      spanNodes.forEach(function (n) {
        var free = (byTarget[n.s.component] || []).filter(function (x) { return !x.node; })[0];
        if (!free) return;
        free.node = n;
        n.step = free;
        matched++;
      });
      if (spanNodes.length && !matched) return null;
      // What has no step of its own hangs from the step that ran it.
      all.forEach(function (n) {
        if (n.step) return;
        if (!n.up) items[0].extra.push(n);
        else if (n.up.step) n.up.step.extra.push(n);
      });

      // Where did it end? The exit is the response's error code: the step
      // whose span failed with it, else the first step after the last one
      // that finished well that can end the request with it.
      var code = data.status >= 400 ? String(prob.code || data.status) : "", fail = -1;
      if (code) {
        spanNodes.some(function (n) {
          if (n.step && spanOrigin(n) && canEnd(n.step, code)) { fail = n.step.i; return true; }
          return false;
        });
        if (fail < 0) {
          var lastOK = -1;
          items.forEach(function (it) { if (it.node && !it.node.s.error) lastOK = it.i; });
          for (var j = lastOK + 1; j < items.length && fail < 0; j++) if (canEnd(items[j], code)) fail = j;
        }
        // A rule leaves no span, and in a loop the steps after it may have run
        // in an earlier turn: the last one that can end the request with it.
        if (fail < 0) {
          items.forEach(function (it) { if (!it.node && it.st.kind !== "tx_commit" && canEnd(it, code)) fail = it.i; });
        }
        if (fail < 0) {
          spanNodes.some(function (n) {
            if (n.step && spanOrigin(n)) { fail = n.step.i; return true; }
            return false;
          });
        }
        if (fail < 0 && !spanNodes.length) {
          items.some(function (it) {
            if (it.st.kind === "handler") { fail = it.i; return true; }
            return false;
          });
        }
        if (fail < 0) return null;
        var f = items[fail];
        f.taken = (f.st.exits || []).filter(function (x) { return x.code === code; })[0] || { code: code, status: data.status };
      }

      // The state of every step: ran, passed (a check that let the request
      // go on), failed, not reached, condition not met, and for the end of a
      // transaction, committed or rolled back. What a step's own span says comes
      // first: the place of a step in the code is only a hint of what ran.
      var met = {}, unmet = {}, lastRan = -1;
      var spanful = function (st) { return st.kind === "call" || st.kind === "use_case" || st.kind === "tx_begin"; };
      items.forEach(function (it) {
        if (it.node) lastRan = it.i;
        if (it.st.when && it.node) met[it.st.when] = true;
      });
      if (spanNodes.length) items.forEach(function (it) {
        if (it.st.when && spanful(it.st) && !it.node && !met[it.st.when]) unmet[it.st.when] = true;
      });
      // Where the steps stopped: at the exit, or at a failure the request went on after.
      var end = fail >= 0 ? fail : lastRan >= 0 && spanOrigin(items[lastRan].node) ? lastRan : items.length;
      var ruled = fail >= 0 && !items[fail].node; // it ended in a rule: the span around it failed because of it
      items.forEach(function (it) {
        var st = it.st, i = it.i;
        if (st.kind === "tx_commit") {
          var b = i - 1;
          while (b >= 0 && !(items[b].st.kind === "tx_begin" && (items[b].st.depth || 0) === (st.depth || 0))) b--;
          it.begin = b >= 0 ? items[b] : null;
          if (it.begin && it.begin.node) it.state = it.begin.node.s.error ? "rollback" : "commit";
          else if (fail >= 0 && b >= 0 && fail >= b && fail < i) it.state = "rollback";
          else if (it.begin && it.begin.state === "unmet") it.state = "unmet";
          else it.state = fail >= 0 && i > fail ? "skip" : "commit";
          return;
        }
        if (i === fail) it.state = "fail";
        else if (it.node) it.state = spanOrigin(it.node) && !(ruled && i < fail) ? "fail" : "ok";
        else if (i > end && i > lastRan) it.state = "skip";
        else if (st.when && unmet[st.when]) it.state = "unmet";
        else if (st.kind === "guard") it.state = "pass";
        else if (st.when && spanful(st) && spanNodes.length) it.state = "unmet";
        else it.state = "ok";
      });
      return { items: items, fail: fail, ran: spanNodes.length > 0 };
    }

    // nest groups the steps into frames, as the flow diagram does: a use case
    // holds the steps under it, and a transaction runs from its begin to its
    // commit.
    function nest(items, from, to) {
      var out = [], i = from;
      while (i < to) {
        var it = items[i], d = it.st.depth || 0, j = i + 1;
        if (it.st.kind === "use_case" || it.st.kind === "tx_begin") {
          while (j < to && (items[j].st.depth || 0) > d) j++;
          var tail = it.st.kind === "tx_begin" && j < to && items[j].st.kind === "tx_commit" && (items[j].st.depth || 0) === d ? items[j] : null;
          out.push({ frame: it.st.kind === "use_case" ? "uc" : "tx", head: it, kids: nest(items, i + 1, j), tail: tail });
          i = tail ? j + 1 : j;
        } else {
          out.push({ item: it });
          i++;
        }
      }
      return out;
    }

    function kicker(text, layer, iconName) {
      var k = el("span", "xf-kick");
      k.appendChild(icon(iconName || ROLE_ICON[layer] || "hash"));
      k.appendChild(doc.createTextNode(text));
      return k;
    }

    // ── the detail of a step, in a modal ──
    // Both flow diagrams, the endpoint's (drawn by the server) and a run's,
    // open their elements in the same modal, built from these pieces.

    function facts(rows) {
      var dl = el("dl", "xf-facts");
      rows.forEach(function (r) {
        if (r[1] == null || r[1] === "") return;
        dl.appendChild(el("dt", null, r[0]));
        var dd = el("dd");
        if (typeof r[1] === "string") dd.textContent = r[1];
        else dd.appendChild(r[1]);
        dl.appendChild(dd);
      });
      return dl;
    }
    function block(title, content) {
      var b = el("div", "xf-block");
      b.appendChild(el("h5", null, title));
      b.appendChild(content);
      return b;
    }
    function link(node) {
      node = node.step || node; // a span laid over a step is that step
      var b = el("button", "xf-link xf-l-" + layerOf(node) + (failed(node) ? " is-err" : ""));
      b.type = "button";
      b.dataset.goto = node.id;
      b.appendChild(el("span", "xf-link-k", stepKick(node)));
      b.appendChild(el("span", "xf-link-t", stepName(node)));
      return b;
    }
    function links(list) {
      var f = el("span", "xf-links");
      list.forEach(function (n) { f.appendChild(link(n)); });
      return f;
    }
    function dhead(kick, layer, title, badge, iconName) {
      var h = el("header", "xf-dh xf-l-" + layer);
      h.appendChild(kicker(kick, layer, iconName));
      h.appendChild(el("h4", "xf-dt", title));
      if (badge) h.appendChild(badge);
      return h;
    }
    function errorBox(msg) {
      var p = el("p", "xf-error");
      p.appendChild(icon("alert"));
      p.appendChild(el("span", null, msg));
      return p;
    }
    function pill(ok, text) { return el("span", "pill " + (ok ? "pill-ok" : "pill-err"), text); }
    function jsonBlock(value) { // value is JSON text
      var pre = el("pre", "res-body xf-json");
      pre.setAttribute("tabindex", "0");
      pre.appendChild(jsonNodes(reindent(value, "  ")));
      return pre;
    }

    // The messages of a WebSocket are no condition, though they may have one.
    function whenText(st, full) {
      if (full && st.when === st.text) return t("conditional");
      var m = /^for each message(?: and (.*))?$/.exec(st.when), c = m ? m[1] : st.when;
      if (c && full) c = t("onlyWhen", c);
      return m ? t("eachMessage") + (c ? ". " + c : "") : c;
    }
    // What the code says about a step: its condition, where it runs, its
    // implementation and source; then the errors it can end the request with
    // (the one a run took marked) and the tables it touches.
    function planRows(st, impl) {
      var rows = [];
      if (st.kind === "guard") rows.push([t("condition"), el("code", null, st.check || st.text)]);
      if (st.when) rows.push([t("when"), whenText(st)]);
      rows.push([t("impl"), st.impl || impl]);
      rows.push([t("source"), st.source]);
      return rows;
    }
    function planBlocks(it, body) {
      var st = it.st, exits = exitsOf(it);
      if (exits.length) {
        var dl = el("dl", "xf-facts xf-exitlist");
        exits.forEach(function (x) {
          var dt = el("dt");
          dt.appendChild(el("span", "xf-exit" + (x === it.taken ? " is-taken" : ""), exitLabel(x)));
          dl.appendChild(dt);
          dl.appendChild(el("dd", null, x.message || ""));
        });
        body.appendChild(block(st.kind === "guard" ? t("exitIfMet") : t("exits"), dl));
      }
      if (st.tables && st.tables.length) {
        body.appendChild(block(t("tables"), facts(st.tables.map(function (tb) {
          return [tb.table, (tb.operations || []).join(", ")];
        }))));
      }
    }

    var flowSeq = 0;

    // walker is the modal both diagrams share: one <dialog> with a header
    // (the element and a close button), its detail, and a footer that walks
    // the elements in diagram order. host holds the elements, each marked with
    // data-xf; render(id, body) fills the detail, starting with a dhead, and
    // returns false for an element it does not know. Arrow keys move between
    // the elements; Enter or Space opens one.
    function walker(host, render) {
      var titleId = "xf-title-" + (++flowSeq);
      var dialog = el("dialog", "xf-modal");
      dialog.setAttribute("aria-labelledby", titleId);
      var box = el("div", "xf-mbox");
      box.setAttribute("tabindex", "-1");
      var top = el("div", "xf-mtop");
      var close = el("button", "icon-btn xf-close");
      close.type = "button";
      close.setAttribute("aria-label", t("close"));
      close.title = t("close");
      close.appendChild(icon("x"));
      var scroller = el("div", "xf-mbody");
      var foot = el("div", "xf-mfoot");
      function navButton(cls, label, iconName, after) {
        var b = el("button", "btn btn-ghost xf-nav " + cls);
        b.type = "button";
        if (!after) b.appendChild(icon(iconName));
        b.appendChild(el("span", null, label));
        if (after) b.appendChild(icon(iconName));
        return b;
      }
      var prev = navButton("xf-prev", t("prevStep"), "arrow-left", false);
      var next = navButton("xf-next", t("nextStep"), "arrow-right", true);
      var pos = el("span", "xf-pos");
      foot.appendChild(prev);
      foot.appendChild(pos);
      foot.appendChild(next);
      box.appendChild(top);
      box.appendChild(scroller);
      box.appendChild(foot);
      dialog.appendChild(box);

      var items = $$("[data-xf]", host), current = -1;
      items.forEach(function (b, i) { b.tabIndex = i === 0 ? 0 : -1; });

      function show(i) {
        var b = items[i];
        if (!b) return;
        var body = el("div", "xf-body");
        if (render(b.dataset.xf, body) === false) return;
        current = i;
        items.forEach(function (x, j) {
          x.tabIndex = j === i ? 0 : -1;
          if (j === i) x.setAttribute("aria-current", "true");
          else x.removeAttribute("aria-current");
        });
        var header = body.firstChild; // dhead: it becomes the modal's title bar
        header.querySelector("h4").id = titleId;
        top.textContent = "";
        top.appendChild(header);
        top.appendChild(close);
        scroller.textContent = "";
        scroller.appendChild(body);
        scroller.scrollTop = 0;
        prev.disabled = i === 0;
        next.disabled = i === items.length - 1;
        pos.textContent = (i + 1) + " / " + items.length;
        if (!dialog.open) dialog.showModal();
      }
      function goto(id) {
        var i = items.findIndex(function (b) { return b.dataset.xf === id; });
        if (i < 0) return;
        show(i);
        box.focus();
      }

      host.addEventListener("click", function (e) {
        var b = e.target.closest("[data-xf]");
        if (b && host.contains(b)) show(items.indexOf(b));
      });
      host.addEventListener("keydown", function (e) {
        var i = items.indexOf(e.target.closest ? e.target.closest("[data-xf]") : null), last = items.length - 1;
        if (i < 0) return;
        // An SVG element is no button: Enter and Space open it here.
        if ((e.key === "Enter" || e.key === " ") && items[i].tagName !== "BUTTON") {
          e.preventDefault();
          show(i);
          return;
        }
        var n = e.key === "ArrowDown" || e.key === "ArrowRight" ? i + 1 : e.key === "ArrowUp" || e.key === "ArrowLeft" ? i - 1 :
          e.key === "Home" ? 0 : e.key === "End" ? last : null;
        if (n === null) return;
        e.preventDefault();
        n = Math.max(0, Math.min(last, n));
        items.forEach(function (b, j) { b.tabIndex = j === n ? 0 : -1; });
        items[n].focus();
      });
      close.addEventListener("click", function () { dialog.close(); });
      prev.addEventListener("click", function () { if (current > 0) show(current - 1); });
      next.addEventListener("click", function () { if (current < items.length - 1) show(current + 1); });
      scroller.addEventListener("click", function (e) {
        var b = e.target.closest("[data-goto]");
        if (b) goto(b.dataset.goto);
      });
      // A click on the backdrop (the dialog itself, outside its box) closes it.
      dialog.addEventListener("click", function (e) { if (e.target === dialog) dialog.close(); });
      dialog.addEventListener("keydown", function (e) {
        if (e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || e.target.closest("pre, input, textarea, [role=tablist], .sql-result")) return;
        if (e.key === "ArrowLeft" && current > 0) { e.preventDefault(); show(current - 1); }
        else if (e.key === "ArrowRight" && current < items.length - 1) { e.preventDefault(); show(current + 1); }
      });
      // Back to the element that was open, so keyboard users keep their place.
      dialog.addEventListener("close", function () { if (items[current]) items[current].focus(); });
      return dialog;
    }

    // ── the endpoint's flow diagram ──
    // The server draws it as SVG and marks every step, error exit and table
    // with data-step (and data-exit or data-table). Selecting one opens its
    // detail in the same modal as a run's flow, from the flow the page carries.
    function mountFlowDiagram() {
      var svg = $("#dg-flow svg", scope), steps = Array.isArray(ep.flow) ? ep.flow : [];
      if (!svg || !steps.length) return;
      var items = {};
      function item(i) {
        var st = steps[i];
        if (!st || typeof st !== "object") return null;
        return items[i] || (items[i] = { kind: "step", id: "p" + i, i: i, st: st, state: "ok", kids: [] });
      }
      $$("[data-step]", svg).forEach(function (g) {
        var s = g.getAttribute("data-step"), exit = g.getAttribute("data-exit"), table = g.getAttribute("data-table");
        var it = s === "start" ? null : item(Number(s));
        if (s !== "start" && !it) return;
        g.dataset.xf = s === "start" ? "start" : exit != null ? "x" + s + ":" + exit : table != null ? "t" + s + ":" + table : "p" + s;
        g.setAttribute("role", "button");
        g.setAttribute("aria-haspopup", "dialog");
        g.setAttribute("aria-label", s === "start" ? t("request") + ": " + ep.method + " " + ep.path :
          exit != null ? t("error") + ": " + exit : table != null ? t("role.database") + ": " + table :
          stepKick(it) + ": " + stepName(it));
      });

      function showStart(body) {
        body.appendChild(dhead(t("request"), "req", ep.method + " " + ep.path, null, "arrow-right"));
        var groups = { path: [], query: [], header: [], cookie: [] };
        (Array.isArray(ep.params) ? ep.params : []).forEach(function (p) {
          if (p && groups[p.in]) groups[p.in].push([p.name, ((p.schema && p.schema.type) || "") + (p.required ? " · " + t("required") : "")]);
        });
        [["pathParams", groups.path], ["queryParams", groups.query], ["headers", groups.header], ["cookies", groups.cookie]].forEach(function (g) {
          if (g[1].length) body.appendChild(block(t(g[0]), facts(g[1])));
        });
        if (ep.hasBody) body.appendChild(block(t("body"), el("p", "xf-note", "JSON")));
        else if (accepted.length) body.appendChild(block(t("body"), el("p", "xf-note", accepted.join(", "))));
        if (usesKey || usesBearer) body.appendChild(block(t("auth"), el("p", "xf-note", authNote())));
      }
      function showPlanned(it, body) {
        var st = it.st;
        if (st.kind === "return") {
          body.appendChild(dhead(t("response"), "res", st.text, null, "arrow-left"));
          body.appendChild(el("p", "xf-note", t("returnText")));
          return;
        }
        body.appendChild(dhead(stepKick(it), layerOf(it), stepName(it), null, STEP_ICON[st.kind] || "hash"));
        if (st.kind === "guard") {
          var x = (st.exits || [])[0];
          body.appendChild(el("p", "xf-note", t("guardText", x ? exitLabel(x) : t("error"))));
        }
        if (st.text && st.kind !== "guard" && st.text !== stepName(it)) body.appendChild(el("p", "xf-lead", st.text));
        body.appendChild(facts(planRows(st)));
        planBlocks(it, body);
      }
      function showExit(it, code, body) {
        var x = (it.st.exits || []).filter(function (e) { return e.code === code; })[0] || { code: code };
        var cls = x.status ? "res s" + Math.floor(x.status / 100) + "xx" : "res";
        body.appendChild(dhead(t("error"), cls, code, x.status ? pill(false, String(x.status)) : null, "alert"));
        if (x.message) body.appendChild(el("p", "xf-lead", x.message));
        body.appendChild(el("p", "xf-note", it.st.kind === "guard" ? t("exitGuard") : t("exitStep")));
        body.appendChild(facts([[t("returnedBy"), links([it])]]));
      }
      function showTable(it, name, body) {
        var tb = (it.st.tables || []).filter(function (x) { return x.table === name; })[0] || { table: name };
        body.appendChild(dhead(t("role.database"), "database", name, null, "database"));
        body.appendChild(facts([
          [t("operations"), (tb.operations || []).join(", ")],
          [t("usedBy"), links([it])]
        ]));
      }

      var dialog = walker(svg, function (id, body) {
        if (id === "start") { showStart(body); return true; }
        var m = /^([ptx])(\d+)(?::([\s\S]*))?$/.exec(id), it = m && item(Number(m[2]));
        if (!it) return false;
        if (m[1] === "x") showExit(it, m[3], body);
        else if (m[1] === "t") showTable(it, m[3], body);
        else showPlanned(it, body);
        return true;
      });
      // Outside the figure: the dialog is HTML, the figure holds the SVG.
      svg.closest(".diagram-box").after(dialog);
    }

    // flow draws the executed flow; each step opens its detail in a modal.
    // mode is "simulate" or "send".
    function flow(data, sent, mode) {
      var spans = data.spans || [], queries = data.queries || [];
      var total = data.duration_ns || 0;
      spans.forEach(function (s) { total = Math.max(total, s.start_ns + s.duration_ns); });
      total = total || 1;
      var roots = flowTree(spans, queries);
      var nodes = { req: { kind: "req", id: "req" }, res: { kind: "res", id: "res" } };
      var path = String(data.url || "").replace(/^https?:\/\/[^/]+/, "");
      var prob = problem(data);
      var plan = overlay(ep.flow, roots, data, prob);
      if (!plan && !roots.length && data.status >= 400) {
        roots = [{ kind: "gate", id: "gate", kids: [], took: data.duration_ns, code: String(prob.code || data.status), detail: prob.detail }];
      }

      var wrap = el("div", "xf");
      var hint = el("p", "xf-hint");
      hint.appendChild(icon("eye"));
      hint.appendChild(doc.createTextNode(plan ? t("flowPlanHint") : t("flowHint")));
      wrap.appendChild(hint);
      if (plan) {
        var legend = el("p", "xf-legend");
        legend.setAttribute("aria-hidden", "true"); // the same words are on every step
        [["ok", t("lg.ran")], ["fail", t("lg.failed")], ["skip", t("lg.skipped")], ["guard", t("lg.check")]].forEach(function (l) {
          legend.appendChild(el("span", "xf-lg xf-lg-" + l[0], l[1]));
        });
        wrap.appendChild(legend);
      }
      var chart = el("div", "xf-chart");
      chart.setAttribute("role", "group");
      chart.setAttribute("aria-label", t("flow"));
      var count = 0;

      function terminal(id, cls) {
        var b = el("button", "xf-term " + cls);
        b.type = "button";
        b.dataset.xf = id;
        b.setAttribute("aria-haspopup", "dialog");
        return b;
      }
      var start = terminal("req", "xf-start");
      start.appendChild(el("span", "xf-term-k", data.method));
      start.appendChild(el("span", "xf-term-t", path));
      chart.appendChild(start);

      function step(node) {
        var layer = layerOf(node), bad = failed(node);
        var b = el("button", "xf-node xf-l-" + layer + (bad ? " is-err" : "") + (bad && origin(node) ? " is-origin" : ""));
        b.type = "button";
        b.dataset.xf = node.id;
        b.setAttribute("aria-haspopup", "dialog");
        b.style.animationDelay = Math.min(count++ * 35, 420) + "ms";
        var top = el("span", "xf-top");
        top.appendChild(kicker(stepKick(node), layer));
        top.appendChild(el("span", "xf-dur", ms(stepTime(node))));
        b.appendChild(top);
        b.appendChild(el("span", "xf-name", stepName(node)));
        if (node.kind === "query") b.appendChild(el("span", "xf-snip", String(node.q.sql || "").replace(/\s+/g, " ")));
        var sub = node.kind === "query" ? tn("rows", node.q.rows) : node.kind === "gate" ? node.detail : node.s.attrs && node.s.attrs.impl;
        var code = node.kind === "span" ? node.s.error_code : node.kind === "gate" ? String(data.status) : "";
        if (sub || code || bad) {
          var line = el("span", "xf-sub");
          if (sub) line.appendChild(el("span", null, sub));
          if (bad) {
            var c = el("span", "xf-code");
            c.appendChild(icon("alert"));
            c.appendChild(doc.createTextNode(code || t("error")));
            line.appendChild(c);
          }
          b.appendChild(line);
        }
        var track = el("span", "xf-bar"), fill = el("span");
        fill.style.left = (100 * stepStart(node) / total).toFixed(2) + "%";
        fill.style.width = Math.max(1.5, 100 * stepTime(node) / total).toFixed(2) + "%";
        track.appendChild(fill);
        b.appendChild(track);
        return b;
      }
      // grow draws a tree of spans and SQL; spans laid over a step of the
      // flow are drawn as that step, not again here.
      function grow(list, into) {
        list.forEach(function (node) {
          if (node.step) return;
          nodes[node.id] = node;
          var li = el("li");
          li.appendChild(step(node));
          var kids = node.kids.filter(function (k) { return !k.step; });
          if (kids.length) li.appendChild(grow(kids, el("ul", "xf-kids")));
          into.appendChild(li);
        });
        return into;
      }

      // ── a step of the flow ──
      function stateLabel(s) {
        return {
          ok: t("state.ok"), pass: t("state.pass"), fail: t("state.fail"), skip: t("state.skip"),
          unmet: t("state.unmet"), commit: t("state.commit"), rollback: t("state.rollback")
        }[s] || s;
      }
      function planNode(it) {
        var st = it.st, layer = layerOf(it), n = it.node || (it.begin && it.begin.node);
        var b = el("button", "xf-node xf-k-" + st.kind.replace(/[^a-z]/g, "-") + " xf-l-" + layer + " is-" + it.state);
        b.type = "button";
        b.dataset.xf = it.id;
        b.setAttribute("aria-haspopup", "dialog");
        b.style.animationDelay = Math.min(count++ * 35, 420) + "ms";
        var top = el("span", "xf-top");
        top.appendChild(kicker(stepKick(it), layer, it.state === "rollback" ? "rotate" : STEP_ICON[st.kind] || "hash"));
        var quiet = it.state === "skip" || it.state === "unmet";
        if (quiet || it.state === "commit" || it.state === "rollback") {
          top.appendChild(el("span", "xf-tag xf-tag-" + it.state, stateLabel(it.state)));
        } else if (it.node) {
          top.appendChild(el("span", "xf-dur", ms(stepTime(it))));
        }
        b.appendChild(top);
        b.appendChild(el("span", "xf-name", stepName(it)));
        if (st.text && st.kind !== "guard" && st.kind !== "tx_commit" && st.text !== stepName(it)) b.appendChild(el("span", "xf-desc", st.text));
        if (st.when) {
          var w = el("span", "xf-when");
          w.appendChild(icon("filter"));
          w.appendChild(el("span", null, whenText(st, true)));
          b.appendChild(w);
        }
        if (st.kind === "guard") {
          // A check is a decision: when its condition holds, the request ends
          // with the check's error; otherwise it goes on.
          var exit = (st.exits || [])[0], br = el("span", "xf-branch");
          var yes = el("span", "xf-br xf-br-yes" + (it.state === "fail" ? " is-taken" : ""));
          yes.appendChild(el("b", null, t("yes")));
          yes.appendChild(el("span", null, exit ? exitLabel(exit) : t("error")));
          var no = el("span", "xf-br xf-br-no" + (it.state === "pass" ? " is-taken" : ""));
          no.appendChild(el("b", null, t("no")));
          no.appendChild(el("span", null, t("goOn")));
          br.appendChild(yes);
          br.appendChild(no);
          b.appendChild(br);
        }
        var own = n && st.kind !== "tx_commit" ? n.kids.filter(function (k) { return k.kind === "query"; }).length : 0;
        if (own || (it.state === "fail" && st.kind !== "guard")) {
          var line = el("span", "xf-sub");
          if (own) line.appendChild(el("span", null, tn("statements", own)));
          if (it.state === "fail") {
            var c = el("span", "xf-code");
            c.appendChild(icon("alert"));
            c.appendChild(doc.createTextNode(it.taken ? it.taken.code : t("error")));
            line.appendChild(c);
          }
          b.appendChild(line);
        }
        if (it.node && !quiet) {
          var track = el("span", "xf-bar"), fill = el("span");
          fill.style.left = (100 * stepStart(it) / total).toFixed(2) + "%";
          fill.style.width = Math.max(1.5, 100 * stepTime(it) / total).toFixed(2) + "%";
          track.appendChild(fill);
          b.appendChild(track);
        }
        return b;
      }
      // The errors a step can end the request with, beside it; the one the
      // request took is filled in. A check shows its error as its "yes" branch.
      function exitList(it) {
        var list = exitsOf(it);
        if (!list.length || it.st.kind === "guard") return null;
        var ul = el("ul", "xf-exits");
        ul.setAttribute("aria-label", t("exits"));
        list.forEach(function (x) {
          var li = el("li", "xf-exit" + (x === it.taken ? " is-taken" : ""));
          li.appendChild(icon(x === it.taken ? "alert" : "arrow-right"));
          li.appendChild(el("span", null, exitLabel(x)));
          if (x.message) li.title = x.message;
          ul.appendChild(li);
        });
        return ul;
      }
      function planRow(it) {
        nodes[it.id] = it;
        var li = el("li", "xf-pi is-" + it.state);
        var row = el("div", "xf-row");
        row.appendChild(planNode(it));
        var exits = exitList(it);
        if (exits) row.appendChild(exits);
        li.appendChild(row);
        if (it.extra.length) {
          it.extra.sort(function (a, b) { return a.start - b.start; });
          li.appendChild(grow(it.extra, el("ul", "xf-kids")));
        }
        return li;
      }
      function planList(entries, cls) {
        var ul = el("ul", "xf-plan" + (cls ? " " + cls : ""));
        entries.forEach(function (e) {
          if (e.item) {
            ul.appendChild(planRow(e.item));
            return;
          }
          var li = el("li", "xf-pi xf-fi is-" + e.head.state);
          var frame = el("div", "xf-frame xf-frame-" + e.frame + (e.tail && e.tail.state === "rollback" ? " is-rolled" : ""));
          frame.appendChild(el("span", "xf-frame-l", e.frame === "tx" ? t("frame.tx") : t("frame.uc")));
          var inner = [{ item: e.head }].concat(e.kids);
          if (e.tail) inner.push({ item: e.tail });
          frame.appendChild(planList(inner));
          li.appendChild(frame);
          ul.appendChild(li);
        });
        return ul;
      }

      if (plan) {
        chart.appendChild(planList(nest(plan.items, 0, plan.items.length), "xf-plan-root"));
      } else {
        chart.appendChild(grow(roots, el("ul", "xf-kids xf-root")));
        if (!roots.length) chart.lastChild.appendChild(el("li", "xf-none", t("noSpans")));
      }

      var end = terminal("res", "xf-end s" + Math.floor(data.status / 100) + "xx");
      end.appendChild(el("span", "xf-term-k", String(data.status)));
      end.appendChild(el("span", "xf-term-t", data.status >= 400 && prob.code ? String(prob.code) : t("response")));
      chart.appendChild(end);
      wrap.appendChild(chart);

      // ── the detail of a step ──
      function timing(startAt, took) {
        return [
          [t("startsAt"), "+" + ms(startAt)],
          [t("duration"), ms(took) + " · " + t("share", Math.round(100 * took / total) + " %")]
        ];
      }

      function showRequest(body) {
        body.appendChild(dhead(t("request"), "req", data.method + " " + path, null, "arrow-right"));
        var got = false;
        // Which cookies were sent, never their values: they are credentials.
        var cookies = {};
        Object.keys(sent.cookies || {}).forEach(function (k) { cookies[k] = REDACTED; });
        [["pathParams", sent.path], ["queryParams", sent.query], ["headers", sent.headers], ["cookies", cookies]].forEach(function (g) {
          var keys = Object.keys(g[1] || {});
          if (!keys.length) return;
          got = true;
          body.appendChild(block(t(g[0]), facts(keys.map(function (k) { return [k, String(g[1][k])]; }))));
        });
        if (sent.upload) {
          // The file is described, never shown: its bytes are the reader's.
          got = true;
          var b64 = String(sent.upload.data || ""), size = Math.floor(b64.length * 3 / 4) - (/==$/.test(b64) ? 2 : /=$/.test(b64) ? 1 : 0);
          body.appendChild(block(t("body"), facts([["Content-Type", sent.upload.content_type],
            ["Content-Disposition", sent.upload.name ? 'attachment; filename="' + sent.upload.name + '"' : "-"],
            ["Content-Length", String(size)]])));
        }
        if (sent.body !== undefined) {
          got = true;
          body.appendChild(block(t("body"), jsonBlock(sent.body)));
        }
        if (sent.as && ep.as) {
          // The caller that the reader chose for this simulation.
          got = true;
          body.appendChild(block(String(ep.as.title), facts([
            [String(ep.as.subject), String(sent.as.subject)],
            [String(ep.as.scopes), sent.as.scopes ? sent.as.scopes.join(" ") : ""],
            [String(ep.as.claims), sent.as.claims ? JSON.stringify(sent.as.claims) : ""]
          ])));
        }
        if (!got) body.appendChild(el("p", "xf-none", t("noInput")));
        if (usesKey || usesBearer) body.appendChild(block(t("auth"), el("p", "xf-note", mode !== "send" ? t("authSkipped") : sentToken() ? t("authBearerSent") : t("authSent", ep.header))));
      }

      function showSpan(node, body) {
        var s = node.s, layer = layerOf(node);
        body.appendChild(dhead(stepKick(node), layer, s.component, pill(!s.error, s.error ? (s.error_code || t("error")) : t("ok"))));
        if (s.error) body.appendChild(errorBox(s.error));
        var rows = [[t("impl"), s.attrs && s.attrs.impl]].concat(timing(s.start_ns, s.duration_ns));
        Object.keys(s.attrs || {}).sort().forEach(function (k) { if (k !== "impl") rows.push([k, s.attrs[k]]); });
        if (node.up) rows.push([t("calledBy"), links([node.up])]);
        var calls = node.kids.filter(function (k) { return k.kind === "span"; });
        if (calls.length) rows.push([t("calls"), links(calls)]);
        body.appendChild(facts(rows));
        var own = node.kids.filter(function (k) { return k.kind === "query"; });
        if (own.length) {
          var list = el("ol", "sql");
          own.forEach(function (k) { list.appendChild(sqlStatement(k.q, k.n)); });
          body.appendChild(block(t("sql") + " · " + tn("statements", own.length), list));
        }
      }

      function showQuery(node, body) {
        var q = node.q;
        body.appendChild(dhead(stepKick(node), "database", stepName(node), pill(!q.error, q.error ? t("error") : tn("rows", q.rows))));
        var rows = [[t("tables"), (q.tables || []).join(", ")]].concat(timing(q.start_ns, q.duration_ns));
        if (node.up) rows.push([t("ranBy"), links([node.up])]);
        body.appendChild(facts(rows));
        var list = el("ol", "sql");
        list.appendChild(sqlStatement(q, node.n));
        body.appendChild(list);
      }

      function violations(body) {
        var bad = Array.isArray(prob.errors) ? prob.errors.filter(function (e) { return e && typeof e === "object"; }) : [];
        if (bad.length) {
          body.appendChild(block(t("violations"), facts(bad.map(function (e) {
            return [String(e.field || "—"), String(e.message || e.rule || "")];
          }))));
        }
      }

      function showGate(node, body) {
        body.appendChild(dhead(t("gate"), "inbound", node.code, pill(false, String(data.status))));
        body.appendChild(el("p", "xf-note", t("gateText")));
        if (node.detail) body.appendChild(errorBox(node.detail));
        violations(body);
      }

      // showStep explains a step of the flow: what it does, what happened to
      // it in this run and why, the errors it can end the request with, and,
      // when it left a span, its timing and SQL.
      function showStep(it, body) {
        var st = it.st, n = it.begin ? null : it.node, s = it.state, taken = it.taken ? exitLabel(it.taken) : "";
        var badge = s === "fail" ? pill(false, it.taken ? it.taken.code : t("error")) :
          s === "rollback" ? pill(false, stateLabel(s)) :
          s === "skip" || s === "unmet" ? el("span", "pill", stateLabel(s)) : pill(true, stateLabel(s));
        body.appendChild(dhead(stepKick(it), layerOf(it), stepName(it), badge, STEP_ICON[st.kind] || "hash"));
        var why = {
          pass: t("why.pass"),
          fail: !it.taken ? "" : st.kind === "guard" ? t("why.guardFail", taken) : t("why.fail", taken),
          skip: t("why.skip"),
          unmet: t("why.unmet"),
          rollback: t("why.rollback"),
          commit: mode === "send" ? t("why.commit") : t("why.commitSim"),
          ok: n ? "" : t("why.inferred")
        }[s];
        if (why) body.appendChild(el("p", "xf-note" + (s === "fail" || s === "rollback" ? " xf-note-err" : ""), why));
        if (st.text && st.kind !== "guard" && st.text !== stepName(it)) body.appendChild(el("p", "xf-lead", st.text));
        if (s === "fail") {
          if (!plan.ran && st.kind === "handler") body.appendChild(el("p", "xf-note", t("gateText")));
          if (it.taken && prob.detail) body.appendChild(errorBox(String(prob.detail)));
          if (it.taken) violations(body);
        }
        var rows = planRows(st, n && n.s.attrs && n.s.attrs.impl);
        if (n) {
          rows = rows.concat(timing(n.s.start_ns, n.s.duration_ns));
          Object.keys(n.s.attrs || {}).sort().forEach(function (k) { if (k !== "impl") rows.push([k, n.s.attrs[k]]); });
          if (n.up) rows.push([t("calledBy"), links([n.up])]);
          var calls = n.kids.filter(function (k) { return k.kind === "span"; });
          if (calls.length) rows.push([t("calls"), links(calls)]);
        }
        if (it.begin) rows.push([t("openedBy"), links([it.begin])]);
        body.appendChild(facts(rows));
        if (n && n.s.error && n.s.error !== prob.detail) body.appendChild(errorBox(n.s.error));
        planBlocks(it, body);
        var own = n ? n.kids.filter(function (k) { return k.kind === "query"; }) : [];
        if (own.length) {
          var list = el("ol", "sql");
          own.forEach(function (k) { list.appendChild(sqlStatement(k.q, k.n)); });
          body.appendChild(block(t("sql") + " · " + tn("statements", own.length), list));
        }
      }

      function showResponse(body) {
        var badge = data.rolled_back ? pill(true, t("rolledBack")) : null;
        body.appendChild(dhead(t("response"), "res s" + Math.floor(data.status / 100) + "xx", String(data.status), badge, "arrow-left"));
        body.appendChild(facts([
          [t("duration"), ms(data.duration_ns)],
          [t("trace"), tn("spans", spans.length) + " · " + tn("statements", queries.length)]
        ]));
        var text = bodyOf(data);
        var p = panels(text + (data.truncated ? "\n" + t("truncated") : ""), data.headers);
        p.className = "xf-panels";
        body.appendChild(p);
      }

      wrap.appendChild(walker(chart, function (id, body) {
        var node = nodes[id];
        if (!node) return false;
        if (node.kind === "req") showRequest(body);
        else if (node.kind === "res") showResponse(body);
        else if (node.kind === "span") showSpan(node, body);
        else if (node.kind === "gate") showGate(node, body);
        else if (node.kind === "step") showStep(node, body);
        else showQuery(node, body);
        return true;
      }));
      return wrap;
    }

    function tabLabel(text, iconName, n) {
      var f = doc.createDocumentFragment();
      f.appendChild(icon(iconName));
      f.appendChild(doc.createTextNode(text));
      if (n != null) f.appendChild(el("span", "tab-n", String(n)));
      return f;
    }

    function waterfall(spans, total) {
      var list = el("ol", "waterfall");
      var end = total || 0, depth = {};
      spans.forEach(function (s) { end = Math.max(end, s.start_ns + s.duration_ns); });
      if (!end) end = 1;
      spans.forEach(function (s, i) {
        depth[s.id] = s.parent ? (depth[s.parent] || 0) + 1 : 0;
        var li = el("li", "wf wf-" + String(s.layer || "").replace(/[^a-z]/g, "") + (s.error ? " wf-err" : ""));
        var name = el("span", "wf-name", " ".repeat(depth[s.id] * 2) + s.component + (s.error_code ? "  → " + s.error_code : ""));
        name.title = s.layer + (s.attrs && s.attrs.impl ? " · " + s.attrs.impl : "") + (s.error ? " · " + s.error : "");
        var track = el("span", "wf-track"), bar = el("span", "wf-bar");
        bar.style.left = (100 * s.start_ns / end).toFixed(2) + "%";
        bar.style.width = Math.max(0.4, 100 * s.duration_ns / end).toFixed(2) + "%";
        bar.style.animationDelay = Math.min(i * 30, 400) + "ms";
        track.appendChild(bar);
        li.appendChild(name);
        li.appendChild(track);
        li.appendChild(el("span", "wf-dur", ms(s.duration_ns)));
        list.appendChild(li);
      });
      return list;
    }

    function section(title, iconName) {
      var s = el("div", "res-section");
      var h = el("h3");
      if (iconName) h.appendChild(icon(iconName));
      h.appendChild(doc.createTextNode(title));
      s.appendChild(h);
      return s;
    }

    // run executes the request on the server and shows everything that
    // happened inside. mode "simulate" runs it in a transaction that is always
    // rolled back; mode "send" runs it for real. sent is what the reader filled
    // in, shown in the request's detail (never the API key).
    var running = false;
    function run(button, mode, payload, sent) {
      if (running || (button && button.hasAttribute("data-denied"))) return; // Ctrl+Enter works while the buttons are off
      running = true;
      var real = mode === "send";
      busy(button, true, t(real ? "sending" : "simulating"));
      fetch(ep.prefix + "/api/" + mode + "/" + encodeURIComponent(ep.id), {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Dovela-CSRF": csrf() },
        body: payloadJSON(payload),
        credentials: "same-origin",
        cache: "no-store"
      }).then(function (res) {
        return res.json().catch(function () { return null; }).then(function (data) {
          if (res.status === 401) return showError(t("expired"));
          if (!res.ok || !data) return showError((data && data.detail) || t(real ? "sendFailed" : "simFailed", res.status));
          out.textContent = "";
          out.appendChild(result(data, sent, mode));
        });
      }).catch(function (e) {
        showError(t(real ? "requestFailed" : "simError", e.message));
      }).finally(function () { running = false; busy(button, false); });
    }

    // payloadJSON is the payload with its body, which is JSON text, as it is.
    function payloadJSON(payload) {
      var rest = Object.assign({}, payload);
      delete rest.body;
      var json = JSON.stringify(rest);
      return payload.body === undefined ? json : json.slice(0, -1) + ',"body":' + payload.body + "}";
    }

    // bodyOf is what the console shows of the body of a response. A file is
    // described, never shown: its bytes could run on the origin of the docs.
    function bodyOf(data) {
      var f = data.file;
      if (f) {
        return [t("fileType", f.content_type), f.name ? t("fileName", f.name) : null,
          t("fileSize", String(f.size)), t("fileDisposition", f.disposition)]
          .filter(Boolean).join("\n") + "\n\n" + t("fileHidden");
      }
      return data.body_json || (data.body !== undefined ? JSON.stringify(data.body) : (data.body_text || ""));
    }

    function result(data, sent, mode) {
      var box = el("div", "res");
      var extra = el("span", "res-meta");
      if (mode === "simulate") extra.appendChild(el("span", "rolled " + (data.rolled_back ? "is-yes" : "is-no"), data.rolled_back ? t("rolledBack") : t("notRolledBack")));
      extra.appendChild(meta(ms(data.duration_ns), "clock"));
      var label = mode === "send" ? t("sent") : t("simulated");
      box.appendChild(head(data.status, label + " · " + data.method + " " + String(data.url || "").replace(/^https?:\/\/[^/]+/, ""), extra));
      if (data.warnings && data.warnings.length) {
        var w = section(t("warnings"), "alert"), ul = el("ul", "warns");
        data.warnings.forEach(function (m) { ul.appendChild(el("li", null, m)); });
        w.appendChild(ul);
        box.appendChild(w);
      }

      // Four views of the same run: the response first, then the executed
      // flow (each step opens its detail), the timeline and every SQL
      // statement.
      var spans = data.spans || [], qs = data.queries || [];
      var flowPanel = flow(data, sent, mode);
      var text = bodyOf(data);
      var resPanel = panels(text + (data.truncated ? "\n" + t("truncated") : ""), data.headers);
      var trPanel = el("div", "res-pad");
      trPanel.appendChild(spans.length ? waterfall(spans, data.duration_ns) : el("p", "muted small", t("noSpans")));
      var sqlPanel = el("div", "res-pad");
      if (qs.length) {
        if (data.values_hidden) sqlPanel.appendChild(el("p", "muted small", t("valuesHidden")));
        var list = el("ol", "sql");
        qs.forEach(function (q, n) { list.appendChild(sqlStatement(q, n)); });
        sqlPanel.appendChild(list);
      } else {
        sqlPanel.appendChild(el("p", "muted small", t("noSQL")));
      }
      box.appendChild(tabs([
        [tabLabel(t("response"), "send"), resPanel],
        [tabLabel(t("flow"), "workflow"), flowPanel],
        [tabLabel(t("trace"), "clock", spans.length), trPanel],
        [tabLabel(t("sql"), "database", qs.length), sqlPanel]
      ], "res-tabs-main"));
      [resPanel, flowPanel, trPanel, sqlPanel].forEach(function (p) { box.appendChild(p); });
      return box;
    }

    function simulate(button) {
      var c = collect();
      if (c.error) return showError(c.error);
      var as = chosenCaller();
      if (as && as.error !== undefined) return showError(as.error);
      if (as) c.req.as = as.caller;
      withUpload(c.req, function (req) { run(button, "simulate", req, req); });
    }

    // chosenCaller reads the caller to simulate as: null when the reader
    // chose none, { caller } when the fields hold one, or { error } with the
    // hint of the field that is wrong. The server checks every bound again.
    // The subject is sent as it was typed, never cut or trimmed: the server
    // refuses one that is too long or has spaces around it, and says so.
    function chosenCaller() {
      if (!asSubject) return null;
      var fields = [asSubject, asScopes, asClaims].filter(Boolean);
      fields.forEach(function (f) { f.removeAttribute("aria-invalid"); });
      var subject = asSubject.value;
      var scopes = asScopes ? asScopes.value.trim() : "", claims = asClaims ? asClaims.value.trim() : "";
      if (!subject.trim() && !scopes && !claims) return null;
      if (!subject.trim()) return wrongField(asSubject);
      var caller = { subject: subject };
      if (scopes) caller.scopes = scopes.split(/\s+/);
      if (claims) {
        var parsed;
        try { parsed = JSON.parse(claims); } catch (e) { return wrongField(asClaims); }
        if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return wrongField(asClaims);
        caller.claims = parsed;
      }
      return { caller: caller };
    }

    // wrongField marks a field as invalid, moves the focus to it and returns
    // its hint as the error to show.
    function wrongField(field) {
      field.setAttribute("aria-invalid", "true");
      field.focus();
      var hintEl = doc.getElementById(field.getAttribute("aria-describedby") || "");
      return { error: hintEl ? hintEl.textContent : "" };
    }

    // asField reports whether node is a field of the caller to simulate as.
    function asField(node) {
      return !!node && (node === asSubject || node === asScopes || node === asClaims);
    }

    // callerBlocksSend reports whether the reader typed a caller to simulate
    // as, and then says why nothing was sent. A real request has the caller
    // of its own credentials, so the choice would be lost: it is never
    // dropped without a word. The reader simulates, or empties the fields.
    function callerBlocksSend() {
      var typed = [asSubject, asScopes, asClaims].some(function (f) { return !!f && f.value.trim() !== ""; });
      if (typed) showError(String((ep.as || {}).send || ""));
      return typed;
    }

    // simulateByKey runs Simulate from the keyboard. It does nothing when the
    // page has no Simulate button that the reader can use now.
    function simulateByKey() {
      var b = $('[data-action="simulate"]', form);
      if (b && !b.disabled) simulate(b);
    }

    // send makes a real request: the server runs it through the application's
    // complete middleware chain (authentication with this key or token, rate limits,
    // logs) and returns it with its trace. Credentials travel in this request's
    // headers only; it is never shown, logged or stored.
    function send(button) {
      if (callerBlocksSend()) return;
      var c = collect();
      if (c.error) return showError(c.error);
      withUpload(c.req, function (req) {
        var payload = { path: req.path, query: req.query, headers: {} };
        Object.keys(req.headers).forEach(function (k) { payload.headers[k] = req.headers[k]; });
        if (key && key.value) payload.headers[ep.header] = key.value;
        if (sentToken()) payload.headers.Authorization = "Bearer " + tokenEl.value.trim();
        if (req.cookies) payload.cookies = req.cookies;
        if (req.body !== undefined) payload.body = req.body;
        if (req.upload) payload.upload = req.upload;
        run(button, "send", payload, req);
      });
    }


    // withUpload adds the chosen file to req, in base64, and calls next with
    // it. An endpoint without an upload calls next at once.
    function withUpload(req, next) {
      if (!uploadEl) return next(req);
      var f = uploadEl.files && uploadEl.files[0];
      if (!f) { uploadEl.setAttribute("aria-invalid", "true"); return showError(t("pickFile")); }
      if (f.size > maxUpload) { uploadEl.setAttribute("aria-invalid", "true"); return showError(t("fileTooLarge", String(maxUpload))); }
      f.arrayBuffer().then(function (buf) {
        var bytes = new Uint8Array(buf), bin = "";
        for (var i = 0; i < bytes.length; i += 0x8000) bin += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
        req.upload = { name: f.name, content_type: uploadType ? uploadType.value : f.type, data: btoa(bin) };
        next(req);
      }, function (e) { showError(t("fileUnread", e && e.message)); });
    }

    // sentToken reports whether the console sends an access token.
    function sentToken() { return !!(usesBearer && tokenEl && tokenEl.value.trim()); }

    // POSIX shell quoting. Credentials and cookies never reach the clipboard:
    // the command reads them from $API_KEY, $TOKEN, $COOKIE_<NAME> or $COOKIE
    // instead.
    function curl() {
      var c = collect();
      if (c.error) return showError(c.error);
      var q = function (s) { return "'" + String(s).replace(/'/g, "'\\''") + "'"; };
      var parts = ["curl"].concat(ep.stream ? "-N" : [], ep.file ? "-OJ" : [], "-X", ep.method, q(location.origin + buildURL(c.req)));
      Object.keys(c.req.headers).forEach(function (k) { parts.push("-H", q(k + ": " + c.req.headers[k])); });
      // Cookies, like credentials, come from $COOKIE_<NAME> (the server
      // quotes their names: curlCookies), and the whole Cookie header
      // (header:"Cookie") from $COOKIE. What the reader typed in a cookie
      // field is never copied: c.req.cookies is not read here.
      // curl ignores -b once a Cookie header is given, so on an endpoint that
      // reads the whole header, $COOKIE holds every cookie, the named ones
      // included, and the command has no -b.
      if (ep.cookieHeader) parts.push("-H", '"Cookie: $COOKIE"');
      else (Array.isArray(ep.cookies) ? ep.cookies : []).forEach(function (a) { parts.push("-b", a); });
      // A token wins over a key on endpoints that accept either.
      if (usesBearer && (sentToken() || !usesKey)) parts.push("-H", '"Authorization: Bearer $TOKEN"');
      else if (usesKey) parts.push("-H", '"' + ep.header + ': $API_KEY"');
      if (c.req.body !== undefined) parts.push("-H", q("Content-Type: application/json"), "--data", q(reindent(c.req.body, "")));
      // An upload reads the file from disk: $FILE is its path, as the key is
      // $API_KEY, and the type is the one chosen here.
      if (uploadEl) {
        var f = uploadEl.files && uploadEl.files[0];
        parts.push("-H", q("Content-Type: " + (uploadType ? uploadType.value : accepted[0] || "")), "--data-binary", '"@$FILE"');
        if (f && f.name) parts.push("-H", q("Content-Disposition: attachment; filename=\"" + f.name.replace(/["\\\r\n]/g, "_") + "\""));
      }
      copy(parts.join(" "), $('[data-action="curl"]', form), t("curlCopied"));
    }

    form.addEventListener("submit", function (e) {
      e.preventDefault();
      // Enter in a field of the caller to simulate as is Simulate (keydown,
      // below). A submit that still comes from one of them never sends.
      if (asField(doc.activeElement)) return simulateByKey();
      send($('[data-action="send"]', form));
    });
    form.addEventListener("click", function (e) {
      var b = e.target.closest("[data-action]");
      if (!b) return;
      if (b.getAttribute("data-action") === "simulate") simulate(b);
      else if (b.getAttribute("data-action") === "curl") curl();
    });
    form.addEventListener("input", function (e) {
      if (e.target === key) apiKey = key.value;
      if (e.target === tokenEl) apiToken = tokenEl.value;
      if (e.target.hasAttribute("data-in")) { e.target.removeAttribute("aria-invalid"); liveURL(); }
      if (e.target === asSubject || e.target === asScopes || e.target === asClaims) e.target.removeAttribute("aria-invalid");
      if (e.target === body) { clearTimeout(timer); timer = setTimeout(checkBody, 250); }
    });
    form.addEventListener("keydown", function (e) {
      if (e.key !== "Enter") return;
      var mod = e.ctrlKey || e.metaKey;
      if (asField(e.target)) {
        // In the fields of the caller to simulate as, Enter and Ctrl+Enter
        // run Simulate and never Send: Send would make a real request
        // without that caller. A plain Enter in the claims is a new line.
        if (e.isComposing || (e.target === asClaims && !mod)) return;
        e.preventDefault();
        simulateByKey();
        return;
      }
      if (mod) {
        e.preventDefault();
        send($('[data-action="send"]', form));
      }
    });
    liveURL();
    checkBody();
    mountFlowDiagram();
  }

  // ───────────────────────────── long labels ─────────────────────────────

  // A .mq label is one line cut with an ellipsis (app.css). The ones the cut
  // hides text of get is-over, with how far the text must travel to show its
  // end; CSS then scrolls them sideways while hovered or focused, at a steady
  // speed. Under reduced motion they get a tooltip instead. Labels are
  // measured when their size changes (ResizeObserver), all reads first, then
  // all writes, and never per frame.
  var MQ_SPEED = 55; // pixels per second
  var sizes = null; // the page's ResizeObserver: labels and table boxes
  var paletteSizes = null;

  function measure(nodes) {
    var marks = [];
    nodes.forEach(function (node) {
      if (!node.isConnected) return;
      if (node.classList.contains("mq")) {
        var text = node.firstElementChild;
        if (text) marks.push({ node: node, text: text, full: text.scrollWidth, box: node.clientWidth });
      } else if (node.classList.contains("table-wrap")) {
        var table = $("table", node);
        if (table) marks.push({ node: node, fit: table.offsetWidth <= node.clientWidth + 1 });
      }
    });
    marks.forEach(function (m) {
      if (m.text === undefined) { m.node.classList.toggle("is-fit", m.fit); return; }
      var dx = m.full - m.box;
      var over = m.box > 0 && dx > 1;
      m.node.classList.toggle("is-over", over);
      if (over) {
        m.node.style.setProperty("--mq-w", m.full + "px");
        m.node.style.setProperty("--mq-x", -dx + "px");
        m.node.style.setProperty("--mq-d", Math.max(0.6, dx / MQ_SPEED).toFixed(2) + "s");
      }
      // The tooltip is ours only where we set it: other titles stay.
      if (over && !animated()) {
        if (!m.node.title) { m.node.title = m.text.textContent; m.node.setAttribute("data-mq-title", ""); }
      } else if (m.node.hasAttribute("data-mq-title")) {
        m.node.removeAttribute("title");
        m.node.removeAttribute("data-mq-title");
      }
    });
  }

  function watchSizes(scope) {
    if (!("ResizeObserver" in window)) return;
    if (!sizes) {
      sizes = new ResizeObserver(function (entries) {
        measure(entries.map(function (en) { return en.target.closest(".table-wrap, .mq") || en.target; }));
      });
    }
    $$(".mq, .table-wrap, .table-wrap > table", scope).forEach(function (n) { sizes.observe(n); });
  }

  // The palette's results change on every keystroke: they get an observer of
  // their own, dropped with them.
  function watchPalette(list) {
    if (!("ResizeObserver" in window)) return;
    if (paletteSizes) paletteSizes.disconnect();
    paletteSizes = new ResizeObserver(function (entries) {
      measure(entries.map(function (en) { return en.target; }));
    });
    $$(".mq", list).forEach(function (n) { paletteSizes.observe(n); });
  }

  // ───────────────────────────── long lists ─────────────────────────────

  // A [data-list] holds [data-item]s (table rows, cards, links), maybe inside
  // [data-group]s (a group hides with its last item). The page lists them
  // all; here they get a filter ([data-list-filter] inputs, which may name
  // several lists), a count that shows how many match ([data-list-count]),
  // a "nothing matches" state and, with data-page-size, pages: a pager, or
  // with data-mode="more" a button that shows the next ones. A link to an
  // item on another page (#err-code) brings that page up.
  var lists = {};
  var announced = 0;

  function mountLists(scope) {
    lists = {};
    $$("[data-list]", scope).forEach(function (box) {
      var own = function (n) { return n.parentElement && n.parentElement.closest("[data-list]") === box; };
      var items = $$("[data-item]", box).filter(own);
      if (!items.length) return;
      var L = {
        id: box.getAttribute("data-list"),
        box: box,
        items: items,
        groups: $$("[data-group]", box).filter(own),
        hay: null,
        view: items,
        size: Number(box.getAttribute("data-page-size")) || 0,
        more: box.getAttribute("data-mode") === "more",
        page: 0,
        q: ""
      };
      L.shown = L.size;
      L.base = L.size;
      L.group = items.map(function (it) {
        var g = it.parentElement.closest("[data-group]");
        return g && box.contains(g) && g !== box ? g : null;
      });
      lists[L.id] = L;
      renderList(L);
    });
    // A filter the browser kept (back, forward) applies again.
    $$("[data-list-filter]", scope).forEach(function (input) { if (input.value) filterLists(input, true); });
  }

  // listEnd is where a list's empty state and pager go: after its table.
  function listEnd(L) {
    return L.box.tagName === "TBODY" ? L.box.closest(".table-wrap") || L.box.closest("table") : L.box;
  }

  function emptyState(L) {
    if (L.none) return L.none;
    var text = L.box.getAttribute("data-empty") || t("listEmpty");
    if (L.box.tagName === "TBODY") {
      var row = el("tr", "list-none");
      var cell = el("td", null, text);
      var head = L.box.closest("table");
      cell.colSpan = head ? Math.max(1, $$("thead th", head).length) : 1;
      row.appendChild(cell);
      L.box.appendChild(row);
      L.none = row;
    } else {
      L.none = el("p", "list-none", text);
      listEnd(L).after(L.none);
    }
    return L.none;
  }

  function pager(L) {
    if (L.pager) return L.pager;
    var nav = el(L.more ? "div" : "nav", "pager" + (L.more ? " pager-more" : ""));
    nav.setAttribute("data-js", "");
    var status = el("span", "pager-status");
    nav.appendChild(status);
    L.pager = { nav: nav, status: status };
    if (L.more) {
      var next = el("button", "btn btn-sm");
      next.type = "button";
      next.addEventListener("click", function () { showMore(L, L.size); });
      var all = el("button", "btn btn-sm btn-ghost", t("showAll"));
      all.type = "button";
      all.addEventListener("click", function () { showMore(L, Infinity); });
      var btns = el("span", "pager-btns");
      btns.appendChild(next);
      btns.appendChild(all);
      nav.appendChild(btns);
      L.pager.next = next;
      L.pager.all = all;
    } else {
      nav.setAttribute("aria-label", t("pages"));
      L.pager.pages = pageControls(function (p) { turn(L, p); });
      nav.appendChild(L.pager.pages.box);
      var sizes = sizeSelect(L.base, L.size, L.items.length, function (n) {
        var first = L.page * L.size; // the first item shown stays in view
        L.size = n;
        turn(L, Math.floor(first / n));
      });
      if (sizes) nav.appendChild(sizes);
    }
    (L.none && L.none.tagName === "P" ? L.none : listEnd(L)).after(nav);
    return L.pager;
  }

  function renderList(L) {
    var total = L.view.length;
    var paged = L.size > 0 && total > L.size;
    var from = 0, to = total, pages = 1;
    if (paged && L.more) {
      to = Math.min(total, L.shown);
    } else if (paged) {
      pages = Math.ceil(total / L.size);
      L.page = Math.max(0, Math.min(L.page, pages - 1));
      from = L.page * L.size;
      to = Math.min(total, from + L.size);
    }
    var on = new Set(L.view.slice(from, to));
    var groups = new Set();
    L.items.forEach(function (it, i) {
      var show = on.has(it);
      if (show && L.group[i]) groups.add(L.group[i]);
      if (it.hidden === !show) return;
      it.hidden = !show;
      // What is not shown is not acted on: a hidden row is never sent selected.
      if (!show) $$('input[type="checkbox"]:checked', it).forEach(function (c) { c.checked = false; });
    });
    L.groups.forEach(function (g) { g.hidden = !groups.has(g); });
    $$('[data-list-count="' + cssEscape(L.id) + '"]').forEach(function (c) {
      c.textContent = L.q ? total + " / " + L.items.length : String(L.items.length);
      c.classList.toggle("is-filtered", !!L.q);
    });
    var form = L.items.length && L.items[0].closest("form");
    if (form) syncCheckAll(form);
    if (total === 0 || L.none) emptyState(L).hidden = total > 0;
    // A reader who chose a bigger page keeps the pager to choose a smaller one.
    var shown = paged || (!L.more && L.size > 0 && total > Math.min(L.size, L.base));
    if (!shown && !L.pager) return;
    var p = pager(L);
    p.nav.hidden = !shown;
    if (!shown) return;
    if (L.more) {
      var left = total - to;
      p.status.textContent = t("showing", to + " " + t("of") + " " + total);
      p.next.textContent = t("showMore", Math.min(L.size, left));
      p.next.hidden = p.all.hidden = left <= 0;
    } else {
      p.status.textContent = t("showing", (from + 1) + "–" + to + " " + t("of") + " " + total);
      p.pages.draw(L.page, pages);
    }
  }

  // turn shows page p and keeps the list's top in view.
  function turn(L, p) {
    L.page = p;
    renderList(L);
    var start = listEnd(L).getBoundingClientRect().top;
    var bar = $(".topbar");
    var below = bar ? bar.getBoundingClientRect().bottom : 0;
    if (start < below) window.scrollBy({ top: start - below - 16, behavior: "instant" });
    var a = doc.activeElement;
    if (a && a.disabled && L.pager && L.pager.pages) (L.page === 0 ? L.pager.pages.next : L.pager.pages.prev).focus();
  }

  function showMore(L, n) {
    var before = Math.min(L.view.length, L.shown);
    L.shown = n === Infinity ? L.view.length : L.shown + n;
    renderList(L);
    // Focus goes on to the first item shown now, as the button may be gone.
    var first = L.view[before];
    if (!first) return;
    var target = first.matches("a, button") ? first : $("a[href], button, summary", first);
    if (!target) {
      // An item with nothing to focus (a table row) takes the focus itself,
      // so the next Tab goes on from it, not from the top of the page.
      if (!first.hasAttribute("tabindex")) first.setAttribute("tabindex", "-1");
      target = first;
    }
    target.focus({ preventScroll: false });
  }

  function filterLists(input, quiet) {
    var terms = fold(input.value).split(/\s+/).filter(Boolean);
    var shown = 0, total = 0;
    input.getAttribute("data-list-filter").split(/\s+/).forEach(function (id) {
      var L = lists[id];
      if (!L) return;
      if (!L.hay) L.hay = L.items.map(function (it) { return fold(it.getAttribute("data-filter") || it.textContent); });
      L.q = terms.join(" ");
      L.view = !terms.length ? L.items : L.items.filter(function (it, i) {
        for (var k = 0; k < terms.length; k++) if (L.hay[i].indexOf(terms[k]) < 0) return false;
        return true;
      });
      L.page = 0;
      L.shown = L.size;
      renderList(L);
      shown += L.view.length;
      total += L.items.length;
    });
    if (!quiet) announce(terms.length ? t("showing", shown + " " + t("of") + " " + total) : "");
  }

  // announce tells screen readers how many items a filter left, once the
  // typing pauses.
  function announce(text) {
    clearTimeout(announced);
    announced = setTimeout(function () {
      var live = $("#list-announcer");
      if (live) live.textContent = text;
    }, 450);
  }

  // revealTarget brings up the item the address points at (#err-code,
  // #table-books) when a filter or a page hides it, then scrolls to it.
  function revealTarget() {
    var node = location.hash ? anchor() : null;
    if (!node || !node.closest("[hidden]")) return;
    var item = node.closest("[data-item]");
    while (item) {
      var box = item.parentElement.closest("[data-list]");
      var L = box && lists[box.getAttribute("data-list")];
      if (!L) break;
      if (L.view.indexOf(item) < 0) {
        $$('[data-list-filter~="' + cssEscape(L.id) + '"]').forEach(function (input) {
          input.value = "";
          filterLists(input, true);
        });
      }
      var at = L.view.indexOf(item);
      if (at >= 0 && L.size) {
        if (L.more) L.shown = Math.max(L.shown, (Math.floor(at / L.size) + 1) * L.size);
        else L.page = Math.floor(at / L.size);
      }
      renderList(L);
      item = box.parentElement && box.parentElement.closest("[data-item]");
    }
    var details = node.closest("details:not([open])");
    if (details) details.open = true;
    node.scrollIntoView();
  }

  // ───────────────────────────── page features ─────────────────────────────

  var observers = [];

  function unmount() {
    observers.forEach(function (o) { o.disconnect(); });
    observers = [];
    if (sizes) { sizes.disconnect(); sizes = null; }
    if (paletteSizes) { paletteSizes.disconnect(); paletteSizes = null; }
    doc.body.style.overflow = ""; // a diagram left in the fallback full screen
  }

  // Highlights the table-of-contents entry of the section being read.
  function mountToc(scope) {
    var links = $$(".toc a[href^='#']", scope);
    if (!links.length || !("IntersectionObserver" in window)) return;
    var visible = {};
    var io = new IntersectionObserver(function (entries) {
      entries.forEach(function (en) { visible[en.target.id] = en.isIntersecting; });
      var first = null;
      links.forEach(function (a) {
        if (!first && visible[a.getAttribute("href").slice(1)]) first = a;
      });
      if (first) links.forEach(function (a) { a.classList.toggle("is-current", a === first); });
    }, { rootMargin: "-20% 0px -55% 0px" });
    links.forEach(function (a) {
      var s = doc.getElementById(a.getAttribute("href").slice(1));
      if (s) io.observe(s);
    });
    observers.push(io);
  }

  // filterSidebar keeps the endpoints whose method, path, summary or ID hold
  // every word typed, opens the groups with a match and counts them.
  function filterSidebar(q, quiet) {
    var terms = fold(q).split(/\s+/).filter(Boolean);
    var shown = 0, total = 0;
    $$(".ep-group").forEach(function (g) {
      var any = false;
      $$("li[data-filter]", g).forEach(function (li) {
        var hay = fold(li.getAttribute("data-filter"));
        var hit = terms.every(function (w) { return hay.indexOf(w) >= 0; });
        li.hidden = !hit;
        total++;
        if (hit) { any = true; shown++; }
      });
      g.hidden = !any;
      if (terms.length && any) g.open = true;
    });
    var none = $(".filter-empty");
    if (none) none.hidden = shown > 0 || !$(".ep-group");
    var count = $("#ep-filter-count");
    var text = terms.length ? shown + " " + t("of") + " " + total : "";
    if (count) count.textContent = text;
    if (!quiet) announce(text && t("showing", text));
  }

  function selectTab(tab) {
    var list = tab.closest('[role="tablist"]');
    var scope = tab.closest(".section") || doc;
    $$('[role="tab"]', list).forEach(function (x) {
      var on = x === tab;
      x.setAttribute("aria-selected", on ? "true" : "false");
      x.tabIndex = on ? 0 : -1;
      var id = x.getAttribute("aria-controls");
      var panel = doc.getElementById(id);
      if (panel) panel.classList.toggle("is-active", on);
      $$('[data-for="' + id + '"]', scope).forEach(function (b) { b.classList.toggle("is-active", on); });
    });
  }

  function fullscreen(button) {
    var box = button.closest(".diagram-box");
    if (!box) return;
    if (doc.fullscreenElement) { doc.exitFullscreen(); return; }
    if (box.classList.contains("is-full")) { fallbackFull(box, false); return; }
    if (box.requestFullscreen && doc.fullscreenEnabled) {
      box.requestFullscreen().catch(function () { fallbackFull(box, true); });
    } else {
      fallbackFull(box, true); // iOS Safari: no element fullscreen
    }
  }

  function fallbackFull(box, on) {
    box.classList.toggle("is-full", on);
    doc.body.style.overflow = on ? "hidden" : "";
    fullLabels(box, on);
  }

  function fullLabels(box, on) {
    $$("[data-fullscreen]", box).forEach(function (b) {
      var label = on ? t("exitFullscreen") : t("fullscreen");
      b.setAttribute("aria-label", label);
      b.title = label;
      setIcon(b, on ? "shrink" : "expand");
    });
  }

  // ─────────────────────── diagram zoom, pan, search ───────────────────────
  //
  // A diagram starts fitted to its box (CSS: max-width 100%). Zooming gives
  // the SVG an explicit size and the figure scrolls, so panning is scrolling:
  // the wheel, the scroll bars, the arrow keys and touch work as usual, and a
  // mouse drag scrolls too. Ctrl + wheel (a trackpad pinch) zooms around the
  // pointer; + - 0 zoom from the keyboard.

  var DG_MIN = 0.1, DG_MAX = 4, DG_STEP = 1.25;
  var dgSizes = typeof ResizeObserver === "function" ? new ResizeObserver(function (entries) {
    entries.forEach(function (en) { dgUpdate(en.target); });
  }) : null;

  function dgSvg(fig) { return fig && $("svg.st-diagram", fig); }
  // dgFigure is the diagram a box's controls act on: the shown tab's.
  function dgFigure(box) { return box && ($(".diagram.is-active", box) || $(".diagram", box)); }
  function dgNatural(svg) {
    return { w: parseFloat(svg.getAttribute("width")) || 0, h: parseFloat(svg.getAttribute("height")) || 0 };
  }
  // dgScale is the scale the diagram is drawn at, fitted or zoomed.
  function dgScale(fig) {
    var svg = dgSvg(fig);
    if (!svg) return 1;
    var r = svg.getBoundingClientRect(), n = dgNatural(svg);
    return r.width && n.w ? r.width / n.w : 1;
  }

  // dgZoom draws the diagram at scale z (null: fitted), keeping the point of
  // the diagram under (cx, cy), or under the middle of the box, in place.
  function dgZoom(fig, z, cx, cy) {
    var svg = dgSvg(fig);
    if (!svg || !fig.clientWidth) return;
    var n = dgNatural(svg), before = svg.getBoundingClientRect(), box = fig.getBoundingClientRect();
    if (cx == null) { cx = box.left + box.width / 2; cy = box.top + box.height / 2; }
    var fx = before.width ? (cx - before.left) / before.width : 0.5;
    var fy = before.height ? (cy - before.top) / before.height : 0.5;
    if (z == null || !n.w) {
      svg.style.width = svg.style.height = svg.style.maxWidth = "";
      fig.classList.remove("is-zoomed");
    } else {
      z = Math.min(DG_MAX, Math.max(DG_MIN, z));
      svg.style.maxWidth = "none";
      svg.style.width = n.w * z + "px";
      svg.style.height = n.h * z + "px";
      fig.classList.add("is-zoomed");
    }
    var after = svg.getBoundingClientRect();
    fig.scrollLeft += after.left + fx * after.width - cx;
    fig.scrollTop += after.top + fy * after.height - cy;
    dgUpdate(fig);
  }

  // dgUpdate shows the scale in the box's controls and whether a drag moves.
  function dgUpdate(fig) {
    if (!fig.clientWidth) return; // a hidden tab
    var box = fig.closest(".diagram-box");
    if (box && dgFigure(box) === fig) {
      var level = $(".dg-level", box);
      if (level) level.textContent = Math.round(dgScale(fig) * 100) + "%";
    }
    fig.classList.toggle("can-pan", fig.scrollWidth > fig.clientWidth + 1 || fig.scrollHeight > fig.clientHeight + 1);
  }

  function dgStep(fig, dir) {
    if (dir === 0) dgZoom(fig, null);
    else dgZoom(fig, dgScale(fig) * (dir > 0 ? DG_STEP : 1 / DG_STEP));
  }

  // dgShow scrolls a part of the diagram to the middle of the box, zoomed in
  // enough to read it.
  function dgShow(fig, part) {
    if (dgScale(fig) < 0.9) dgZoom(fig, 1);
    var r = part.getBoundingClientRect(), box = fig.getBoundingClientRect();
    var rect = fig.closest(".diagram-box").getBoundingClientRect();
    if (rect.top < 0 || rect.bottom > innerHeight) fig.closest(".diagram-box").scrollIntoView({ block: "nearest", behavior: animated() ? "smooth" : "auto" });
    fig.scrollTo({
      left: fig.scrollLeft + r.left + r.width / 2 - (box.left + box.width / 2),
      top: fig.scrollTop + r.top + r.height / 2 - (box.top + box.height / 2),
      behavior: animated() ? "smooth" : "auto"
    });
  }

  // dgSearch marks the tables matching q, or holding a column that does, and
  // shows the current one: tables by name first, then by column.
  function dgSearch(input, step) {
    var box = input.closest(".diagram-box"), fig = dgFigure(box), svg = dgSvg(fig);
    if (!svg) return;
    var q = input.value.trim().toLowerCase();
    var count = $(".dg-count", box), buttons = $$("[data-dg-step]", box);
    if (step == null) {
      $$(".is-hit, .is-current", svg).forEach(function (g) { g.classList.remove("is-hit", "is-current"); });
      var byName = [], byColumn = [];
      if (q) {
        $$("[data-entity]", svg).forEach(function (g) {
          var cols = $$("[data-column]", g).filter(function (c) { return c.getAttribute("data-column").toLowerCase().indexOf(q) >= 0; });
          var named = g.getAttribute("data-entity").toLowerCase().indexOf(q) >= 0;
          if (!named && !cols.length) return;
          g.classList.add("is-hit");
          cols.forEach(function (c) { c.classList.add("is-hit"); });
          (named ? byName : byColumn).push(g);
        });
      }
      box.dgHits = byName.concat(byColumn);
      box.dgAt = 0;
      box.dgQuery = input.value;
      svg.classList.toggle("is-searching", !!q);
    } else if (box.dgHits && box.dgHits.length) {
      var prev = box.dgHits[box.dgAt];
      if (prev) prev.classList.remove("is-current");
      box.dgAt = (box.dgAt + step + box.dgHits.length) % box.dgHits.length;
    }
    var hits = box.dgHits || [];
    buttons.forEach(function (b) { b.disabled = hits.length < 2; });
    count.textContent = !q ? "" : hits.length ? t("dgCount").replace("{i}", String(box.dgAt + 1)).replace("{n}", String(hits.length)) : t("dgNone");
    var cur = hits[box.dgAt];
    if (cur) { cur.classList.add("is-current"); dgShow(fig, cur); }
  }

  function mountDiagrams(scope) {
    if (dgSizes) dgSizes.disconnect();
    $$(".diagram", scope).forEach(function (fig) {
      if (!dgSvg(fig)) return;
      if (dgSizes) dgSizes.observe(fig);
      dgUpdate(fig);
      if (fig.dataset.dg) return;
      fig.dataset.dg = "1";

      fig.addEventListener("wheel", function (e) {
        if (!e.ctrlKey && !e.metaKey) return;
        e.preventDefault();
        var dy = e.deltaMode === 1 ? e.deltaY * 16 : e.deltaMode === 2 ? e.deltaY * 400 : e.deltaY;
        dgZoom(fig, dgScale(fig) * Math.exp(-Math.max(-100, Math.min(100, dy)) * 0.0025), e.clientX, e.clientY);
      }, { passive: false });

      // A mouse drag scrolls; touch scrolls natively. The pointer is captured
      // only once the drag starts, so a click still reaches what it is on.
      var drag = null, dragged = false;
      fig.addEventListener("pointerdown", function (e) {
        if (e.pointerType !== "mouse" || e.button !== 0 || !fig.classList.contains("can-pan")) return;
        if (e.target.closest("a, button, input, select, textarea")) return;
        drag = { id: e.pointerId, x: e.clientX, y: e.clientY, left: fig.scrollLeft, top: fig.scrollTop, on: false };
      });
      fig.addEventListener("pointermove", function (e) {
        if (!drag || e.pointerId !== drag.id) return;
        var dx = e.clientX - drag.x, dy = e.clientY - drag.y;
        if (!drag.on) {
          if (Math.abs(dx) + Math.abs(dy) < 5) return;
          drag.on = true;
          fig.classList.add("is-panning");
          try { fig.setPointerCapture(e.pointerId); } catch (err) { /* the pointer is gone */ }
        }
        fig.scrollLeft = drag.left - dx;
        fig.scrollTop = drag.top - dy;
      });
      var stop = function () {
        if (!drag) return;
        dragged = drag.on;
        drag = null;
        fig.classList.remove("is-panning");
      };
      fig.addEventListener("pointerup", stop);
      fig.addEventListener("pointercancel", stop);
      fig.addEventListener("lostpointercapture", stop);
      // The click that ends a drag opens nothing.
      fig.addEventListener("click", function (e) {
        if (!dragged) return;
        dragged = false;
        e.preventDefault();
        e.stopPropagation();
      }, true);
      fig.addEventListener("pointerdown", function () { dragged = false; }, true);

      fig.addEventListener("keydown", function (e) {
        if (e.target !== fig || e.ctrlKey || e.metaKey || e.altKey) return;
        var dir = { "+": 1, "=": 1, "-": -1, "_": -1, "0": 0 }[e.key];
        if (dir == null) return;
        e.preventDefault();
        dgStep(fig, dir);
      });
    });

    $$("[data-dg-search]", scope).forEach(function (input) {
      if (input.dataset.dg) return;
      input.dataset.dg = "1";
      var timer = 0;
      input.addEventListener("input", function () {
        clearTimeout(timer);
        timer = setTimeout(function () { dgSearch(input); }, 150);
      });
      input.addEventListener("keydown", function (e) {
        if (e.key === "Enter") {
          e.preventDefault();
          clearTimeout(timer);
          var box = input.closest(".diagram-box");
          if (box.dgQuery !== input.value) dgSearch(input); else dgSearch(input, e.shiftKey ? -1 : 1);
        } else if (e.key === "Escape" && input.value) {
          e.preventDefault();
          e.stopPropagation();
          input.value = "";
          dgSearch(input);
        }
      });
      input.addEventListener("search", function () { if (!input.value) dgSearch(input); }); // the clear button
    });
  }

  function mountLogin() {
    var keyInput = $("#key"), caps = $("#caps");
    if (!keyInput || !caps) return;
    var check = function (e) {
      if (e.getModifierState) caps.hidden = !e.getModifierState("CapsLock");
    };
    keyInput.addEventListener("keydown", check);
    keyInput.addEventListener("keyup", check);
    keyInput.addEventListener("blur", function () { caps.hidden = true; });
  }

  function mount() {
    var scope = $("main .page") || doc;
    mountToc(scope);
    mountConsole(scope);
    mountLogin();
    mountLists(scope);
    mountDiagrams(scope);
    watchSizes(doc);
    revealTarget();
    var cur = $('.side-endpoints a[aria-current="page"]');
    var side = $("#sidebar");
    if (cur && side && window.matchMedia("(min-width: 64rem)").matches) {
      var top = cur.offsetTop - side.clientHeight / 2;
      if (cur.offsetTop < side.scrollTop || cur.offsetTop > side.scrollTop + side.clientHeight - 40) side.scrollTop = Math.max(0, top);
    }
    var f = $("#ep-filter");
    if (f && f.value) filterSidebar(f.value, true);
    var shortcut = $("[data-shortcut]");
    if (shortcut && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent)) shortcut.textContent = "⌘ K";
  }

  // viewBoxes returns the boxes in view that a select-all box stands for.
  function viewBoxes(all) {
    return $$('input[type="checkbox"][name="' + cssEscape(all.getAttribute("data-check-all")) + '"]', all.form)
      .filter(function (c) { return !c.closest("[hidden]"); });
  }

  // syncCheckAll shows on each select-all box of a form what the boxes in
  // view hold: all checked, some (indeterminate) or none.
  function syncCheckAll(form) {
    $$("[data-check-all]", form).forEach(function (all) {
      var boxes = viewBoxes(all);
      var on = boxes.filter(function (c) { return c.checked; }).length;
      all.checked = on > 0 && on === boxes.length;
      all.indeterminate = on > 0 && on < boxes.length;
    });
  }

  // ───────────────────────────── global events ─────────────────────────────

  // A button with data-confirm asks before its form is sent (the dead
  // letters' requeue and discard).
  doc.addEventListener("submit", function (e) {
    var b = e.submitter;
    var msg = b && b.getAttribute("data-confirm");
    if (msg && !window.confirm(msg)) e.preventDefault();
  });

  // A checkbox with data-check-all="name" checks every box of that name in
  // its form.
  doc.addEventListener("change", function (e) {
    if (!(e.target instanceof Element) || !e.target.form) return;
    var all = e.target.closest("[data-check-all]");
    if (all) {
      // Only the rows in view: a filter or a page hides the others.
      viewBoxes(all).forEach(function (c) { c.checked = all.checked; });
    }
    syncCheckAll(e.target.form);
  });

  doc.addEventListener("click", function (e) {
    var target = e.target;
    if (!(target instanceof Element)) return;
    var plain = e.button === 0 && !e.ctrlKey && !e.metaKey && !e.shiftKey && !e.altKey;

    var pref = target.closest("[data-pref]");
    if (pref && plain) {
      e.preventDefault();
      if (pref.getAttribute("data-pref") === "theme") setTheme(pref.getAttribute("data-value"), pref);
      else if (pref.getAttribute("aria-current") !== "true") navigate(pref.href, { replace: true, fresh: true, y: scrollY, focus: false });
      return;
    }
    if (target.closest("[data-palette-open]") && plain) {
      if (openPalette()) e.preventDefault();
      return;
    }
    var item = target.closest(".pi");
    if (item) { choose(Number(item.getAttribute("data-index"))); return; }
    var dlg = $("#palette");
    if (dlg && target === dlg) { dlg.close(); return; } // click on the backdrop

    var cp = target.closest("[data-copy]");
    if (cp) {
      var src = $(cp.getAttribute("data-copy"));
      if (src) copy(src.value || src.textContent, cp);
      return;
    }
    var cpt = target.closest("[data-copy-text]");
    if (cpt) { copy(cpt.getAttribute("data-copy-text"), cpt); return; }

    var tab = target.closest('[role="tablist"][data-js] [role="tab"]');
    if (tab) { selectTab(tab); return; }

    var full = target.closest("[data-fullscreen]");
    if (full) { fullscreen(full); return; }

    var zoom = target.closest("[data-zoom]");
    if (zoom) {
      var zf = dgFigure(zoom.closest(".diagram-box"));
      if (zf) dgStep(zf, { "in": 1, out: -1, fit: 0 }[zoom.getAttribute("data-zoom")] || 0);
      return;
    }
    var dstep = target.closest("[data-dg-step]");
    if (dstep) {
      var di = $("[data-dg-search]", dstep.closest(".diagram-box"));
      if (di) dgSearch(di, Number(dstep.getAttribute("data-dg-step")));
      return;
    }

    var pw = target.closest("[data-pw-toggle]");
    if (pw) {
      var input = pw.parentNode.querySelector("input");
      var show = input.type === "password";
      input.type = show ? "text" : "password";
      pw.setAttribute("aria-pressed", show ? "true" : "false");
      // A cookie field names its cookie in the label of its button.
      var pwLabel = show ? pw.getAttribute("data-hide") || t("hide") : pw.getAttribute("data-show") || t("show");
      pw.setAttribute("aria-label", pwLabel);
      pw.title = pwLabel;
      setIcon(pw, show ? "eye-off" : "eye");
      input.focus();
      return;
    }

    var a = target.closest("a[href]");
    if (!a || e.defaultPrevented || !plain || !routable(a)) return;
    if (samePage(a) && a.hash) return; // same-page anchor: the browser scrolls
    e.preventDefault();
    navigate(a.href, { push: true });
  });

  // Prefetch on hover intent, so the click feels instant.
  var hoverTimer = 0;
  doc.addEventListener("pointerover", function (e) {
    var a = e.target instanceof Element && e.target.closest("a[href]");
    if (!a || a.hasAttribute("data-pref") || !routable(a) || samePage(a)) return;
    clearTimeout(hoverTimer);
    hoverTimer = setTimeout(function () {
      var u = new URL(a.href);
      u.hash = "";
      load(u.href).catch(function () {});
    }, 80);
  });
  doc.addEventListener("pointerout", function () { clearTimeout(hoverTimer); });

  doc.addEventListener("input", function (e) {
    var target = e.target;
    if (target.id === "ep-filter") filterSidebar(target.value);
    else if (target.id === "palette-q") renderPalette(target.value);
    else if (target.hasAttribute && target.hasAttribute("data-list-filter")) filterLists(target);
  });

  doc.addEventListener("keydown", function (e) {
    var target = e.target;
    if ((e.key === "k" || e.key === "K") && (e.ctrlKey || e.metaKey) && !e.altKey) {
      var dlg = $("#palette");
      if (!dlg) return;
      e.preventDefault();
      if (dlg.open) dlg.close();
      else openPalette();
      return;
    }
    if (e.key === "/" && !typing(target) && !e.ctrlKey && !e.metaKey && !e.altKey) {
      if (openPalette()) e.preventDefault();
      return;
    }
    if (target.id === "palette-q") {
      if (e.key === "ArrowDown") { e.preventDefault(); select(active + 1); }
      else if (e.key === "ArrowUp") { e.preventDefault(); select(active - 1); }
      else if (e.key === "Enter") { e.preventDefault(); if (active >= 0) choose(active); }
      return;
    }
    var filter = target.id === "ep-filter" || (target.hasAttribute && target.hasAttribute("data-list-filter"));
    // Enter in a filter never sends a form, should one be placed around it.
    if (filter && e.key === "Enter") { e.preventDefault(); return; }
    if (e.key === "Escape" && target.value && filter) {
      e.preventDefault();
      target.value = "";
      target.dispatchEvent(new Event("input", { bubbles: true }));
      return;
    }
    var tab = target.closest && target.closest('[role="tablist"][data-js] [role="tab"]');
    if (tab && /^(ArrowRight|ArrowLeft|Home|End)$/.test(e.key)) {
      var tabs = $$('[role="tab"]', tab.parentNode), i = tabs.indexOf(tab);
      if (e.key === "ArrowRight") i = (i + 1) % tabs.length;
      else if (e.key === "ArrowLeft") i = (i - 1 + tabs.length) % tabs.length;
      else i = e.key === "Home" ? 0 : tabs.length - 1;
      e.preventDefault();
      tabs[i].focus();
      selectTab(tabs[i]);
      return;
    }
    if (e.key === "Escape") {
      var box = $(".diagram-box.is-full");
      if (box) fallbackFull(box, false);
    }
  });

  doc.addEventListener("pointermove", function (e) {
    var item = e.target instanceof Element && e.target.closest(".pi");
    if (item && item.getAttribute("aria-selected") !== "true") select(Number(item.getAttribute("data-index")));
  });

  doc.addEventListener("fullscreenchange", function () {
    $$(".diagram-box").forEach(function (box) { fullLabels(box, doc.fullscreenElement === box); });
  });

  // The drawer closes when the window grows into the desktop layout.
  var desktop = window.matchMedia("(min-width: 64rem)");
  if (desktop.addEventListener) desktop.addEventListener("change", function () { if (desktop.matches) closeSidebar(); });

  // Pagers show fewer page numbers on a narrow screen.
  if (narrow.addEventListener) narrow.addEventListener("change", function () {
    prunePagers();
    pagers.forEach(function (c) { if (c.box.isConnected) c.draw(c.page, c.pages); });
  });

  // A link to an item a filter or a page hides brings it up.
  window.addEventListener("hashchange", revealTarget);

  // Labels cut short scroll, or get a tooltip under reduced motion.
  if (reduced.addEventListener) reduced.addEventListener("change", function () { measure($$(".mq")); });

  // "system" follows the OS live; keep the browser chrome color in step.
  var dark = window.matchMedia("(prefers-color-scheme: dark)");
  if (dark.addEventListener) dark.addEventListener("change", themeColor);

  // Printing shows everything: open every disclosure, then restore.
  var closed = [];
  window.addEventListener("beforeprint", function () {
    closed = $$("details:not([open])");
    closed.forEach(function (d) { d.open = true; });
    // Every item a page hides is printed too; a filter still applies.
    Object.keys(lists).forEach(function (id) {
      var L = lists[id];
      L.printSize = L.size;
      L.size = 0;
      renderList(L);
    });
  });
  window.addEventListener("afterprint", function () {
    closed.forEach(function (d) { d.open = false; });
    Object.keys(lists).forEach(function (id) {
      var L = lists[id];
      if (L.printSize === undefined) return;
      L.size = L.printSize;
      delete L.printSize;
      renderList(L);
    });
    closed = [];
  });

  // A page restored from the back/forward cache may show a stale theme.
  window.addEventListener("pageshow", function (e) {
    if (!e.persisted) return;
    var m = /(?:^|;\s*)dovela_docs_theme=(system|light|dark)/.exec(doc.cookie);
    if (m && m[1] !== root.getAttribute("data-theme")) setTheme(m[1]);
  });

  themeColor();
  mount();
  // A reload, or a return from another site, keeps the reader's place.
  if (history.state && typeof history.state.y === "number") window.scrollTo({ top: history.state.y, behavior: "instant" });
})();
