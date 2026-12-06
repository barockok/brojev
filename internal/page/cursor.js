// brojev pointer overlay. Runs in brojev's isolated world of the TOP frame
// only, so page scripts see neither this code nor its state. It draws, for a
// person watching a headed window, a pointer, a click ripple, a typing badge
// with a field outline, and a scroll hint.
//
// Rules the page must never feel:
//  - one fixed, zero-size host appended to <html> (no layout effect), with a
//    CLOSED shadow root, pointer-events:none and the largest z-index, so
//    elementFromPoint and hit testing never return it;
//  - nothing here throws into the page: every entry point is wrapped, and no
//    listener is added to the page's events;
//  - no <style> element and no stylesheet: styling goes through the CSSOM
//    (el.style) and animation through the Web Animations API, neither of
//    which a strict style-src CSP blocks.
(() => {
  const VERSION = 1;
  if (globalThis.__bjCursor && globalThis.__bjCursor.v === VERSION) return;
  // Subframes get the script too (addScriptToEvaluateOnNewDocument runs in
  // every frame); only the top frame draws. Coordinates are top-level
  // viewport coordinates, which already include iframe offsets.
  try { if (window.top !== window) return; } catch (e) { return; }

  const ATTR = "data-brojev-cursor";
  const IDLE_MS = 3000;
  const S = {
    host: null, root: null, ptr: null, ripples: null, hl: null, badge: null, hint: null,
    x: 0, y: 0, has: false, hidden: 0, idle: 0, typeOff: 0, hintOff: 0, anim: null, booted: false,
  };

  const imp = (el, css) => {
    for (const [k, v] of Object.entries(css)) el.style.setProperty(k, String(v), "important");
  };
  const svg = (tag, attrs) => {
    const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [k, v] of Object.entries(attrs || {})) e.setAttribute(k, v);
    return e;
  };

  // build creates the host once per document; a host that the page removed
  // (document.write, replaced <html>) is rebuilt.
  const build = () => {
    const de = document.documentElement;
    if (!de) return false;
    if (S.host && S.host.isConnected && S.host.parentNode === de) return true;
    for (const old of document.querySelectorAll("[" + ATTR + "]")) old.remove();
    const host = document.createElement("div");
    host.setAttribute(ATTR, "");
    imp(host, {
      all: "initial", position: "fixed", top: "0", left: "0", width: "0", height: "0",
      overflow: "visible", "pointer-events": "none", "z-index": "2147483647",
      contain: "none", opacity: "1", transition: "opacity .4s ease",
      display: S.hidden > 0 ? "none" : "block",
    });
    const root = host.attachShadow({ mode: "closed" });
    const layer = (css) => { const d = document.createElement("div"); imp(d, Object.assign({ position: "absolute", "pointer-events": "none" }, css)); root.appendChild(d); return d; };

    S.hl = layer({ left: "0", top: "0", width: "0", height: "0", display: "none", "border-radius": "6px", "box-sizing": "border-box",
      "box-shadow": "0 0 0 2px rgba(37,99,235,.95), 0 0 0 6px rgba(37,99,235,.28)", transition: "opacity .2s ease" });
    S.ripples = layer({ left: "0", top: "0", width: "0", height: "0" });
    S.hint = layer({ left: "0", top: "0", display: "none", width: "26px", height: "26px", "border-radius": "13px",
      background: "rgba(17,24,39,.92)", border: "1.5px solid #fff", "box-sizing": "border-box",
      "box-shadow": "0 1px 4px rgba(0,0,0,.45)" });
    const a = svg("svg", { width: "23", height: "23", viewBox: "0 0 24 24" });
    a.appendChild(svg("path", { d: "M12 6 L12 18 M7 11 L12 6 L17 11", fill: "none", stroke: "#fff", "stroke-width": "2.2", "stroke-linecap": "round", "stroke-linejoin": "round" }));
    imp(a, { display: "block", position: "absolute", left: "0", top: "0" });
    S.hint.appendChild(a);
    S.hint._arrow = a;

    S.badge = layer({ left: "0", top: "0", display: "none", padding: "3px 9px 3px 8px", "border-radius": "11px",
      background: "rgba(17,24,39,.94)", color: "#fff", font: "600 11px/14px system-ui,-apple-system,Segoe UI,sans-serif",
      "letter-spacing": ".02em", "white-space": "nowrap", border: "1.5px solid #fff", "box-sizing": "border-box",
      "box-shadow": "0 1px 4px rgba(0,0,0,.45)" });
    const label = document.createElement("span");
    label.textContent = "typing";
    S.badge.appendChild(label);
    S.badge._dots = [];
    for (let i = 0; i < 3; i++) {
      const d = document.createElement("span");
      d.textContent = ".";
      imp(d, { display: "inline-block", "margin-left": "1px" });
      S.badge.appendChild(d);
      S.badge._dots.push(d);
    }

    // The arrow tip is the element's (0,0): the wrapper is moved to the
    // pointer position and the shape is drawn from its tip.
    S.ptr = layer({ left: "0", top: "0", width: "0", height: "0", display: "none", "will-change": "transform" });
    const p = svg("svg", { width: "34", height: "40", viewBox: "-2 -2 26 30" });
    p.appendChild(svg("path", {
      d: "M0 0 L0 18.5 L4.6 14.3 L7.7 21.4 L10.8 20.1 L7.7 13.1 L13.8 13.1 Z",
      fill: "#111827", stroke: "#fff", "stroke-width": "1.7", "stroke-linejoin": "round",
    }));
    imp(p, { display: "block", position: "absolute", left: "-2.6px", top: "-2.6px", overflow: "visible",
      filter: "drop-shadow(0 1px 2px rgba(0,0,0,.5))" });
    S.ptr.appendChild(p);

    S.host = host;
    S.root = root;
    de.appendChild(host);
    return true;
  };

  // Not !important: an important inline declaration beats the Web Animations
  // that drive the same property, so the pointer's trip (transform) and the
  // ripple's fade (opacity) must be set without it.
  const place = (el, x, y) => { el.style.setProperty("transform", "translate(" + x + "px," + y + "px)"); };

  const wake = () => {
    if (!S.host) return;
    S.host.style.setProperty("opacity", "1", "important");
    clearTimeout(S.idle);
    // Fade out when nothing has happened for a while; the host stays (cheap)
    // until the setting is turned off or the tab closes.
    S.idle = setTimeout(() => { try { if (S.host) S.host.style.setProperty("opacity", "0", "important"); } catch (e) {} }, IDLE_MS);
  };

  const safe = (fn) => (...a) => { try { return fn(...a); } catch (e) { return null; } };

  const API = {
    v: VERSION,

    // ensure builds the host (and, for a document that has no <html> yet,
    // waits for it) without showing anything.
    ensure: safe(() => {
      if (build()) return true;
      if (!S.booted) {
        S.booted = true;
        const mo = new MutationObserver(() => { if (document.documentElement) { mo.disconnect(); try { build(); } catch (e) {} } });
        mo.observe(document, { childList: true });
      }
      return false;
    }),

    // move shows the pointer and animates it along pts ([[offset 0..1, x, y],
    // ...], offsets increasing) over dur ms. The caller waits for dur; a dur of
    // 0 jumps. S.x/S.y are final at once so state() reports the target.
    move: safe((pts, dur) => {
      if (!build()) return false;
      const last = pts[pts.length - 1];
      S.x = last[1]; S.y = last[2];
      S.has = true;
      if (S.anim) { S.anim.cancel(); S.anim = null; }
      S.ptr.style.setProperty("display", "block", "important");
      place(S.ptr, S.x, S.y);
      if (dur > 0 && pts.length > 1 && S.ptr.animate) {
        const kf = pts.map((p) => ({ offset: p[0], transform: "translate(" + p[1] + "px," + p[2] + "px)" }));
        const anim = S.ptr.animate(kf, { duration: dur, easing: "linear", fill: "none" });
        S.anim = anim;
        anim.onfinish = () => { if (S.anim === anim) S.anim = null; };
      }
      wake();
      return true;
    }),

    // ripple marks a click at (x, y). kind: left, right, middle, double.
    ripple: safe((x, y, kind) => {
      if (!build()) return false;
      const color = kind === "right" ? "249,115,22" : kind === "middle" ? "168,85,247" : "59,130,246";
      const one = (delay, size) => {
        const r = document.createElement("div");
        imp(r, { position: "absolute", left: x - size / 2 + "px", top: y - size / 2 + "px", width: size + "px", height: size + "px",
          "border-radius": "50%", "box-sizing": "border-box", border: "3px solid rgba(" + color + ",1)",
          background: "rgba(" + color + ",.34)", "pointer-events": "none",
          // A thin white edge on both sides keeps the ring visible on dark pages.
          "box-shadow": "0 0 0 1.5px rgba(255,255,255,.9), inset 0 0 0 1.5px rgba(255,255,255,.9)" });
        S.ripples.appendChild(r);
        if (!r.animate) { setTimeout(() => r.remove(), 400); return; }
        const a = r.animate([
          { transform: "scale(.3)", opacity: 1 },
          { transform: "scale(.85)", opacity: 0.9, offset: 0.55 },
          { transform: "scale(1.1)", opacity: 0 },
        ], { duration: 650, delay, easing: "cubic-bezier(.2,.7,.3,1)", fill: "both" });
        a.onfinish = () => r.remove();
      };
      one(0, 46);
      if (kind === "double") one(150, 46);
      wake();
      return true;
    }),

    // typing outlines the field (rect [x, y, w, h] in viewport px, or the
    // focused editable element when rect is null) and shows the badge beside
    // the pointer. on=false hides both after a short linger so a one-shot
    // insert is still seen.
    typing: safe((on, rect) => {
      if (!build()) return false;
      clearTimeout(S.typeOff);
      if (!on) {
        S.typeOff = setTimeout(() => {
          try { S.hl.style.setProperty("display", "none", "important"); S.badge.style.setProperty("display", "none", "important"); } catch (e) {}
        }, 600);
        return true;
      }
      let r = rect;
      if (!r) {
        const el = document.activeElement;
        if (el && el !== document.body && el !== document.documentElement && (el.isContentEditable || /^(input|textarea)$/i.test(el.localName))) {
          const b = el.getBoundingClientRect();
          r = [b.x, b.y, b.width, b.height];
        }
      }
      if (r) {
        imp(S.hl, { display: "block", left: r[0] - 1 + "px", top: r[1] - 1 + "px", width: r[2] + 2 + "px", height: r[3] + 2 + "px" });
      }
      // Beside the pointer; with no pointer yet, above the field's corner.
      let bx = S.has ? S.x + 18 : r ? r[0] : 12;
      let by = S.has ? S.y + 24 : r ? r[1] - 26 : 12;
      bx = Math.max(4, Math.min(bx, innerWidth - 80));
      by = Math.max(4, Math.min(by, innerHeight - 24));
      imp(S.badge, { display: "block", left: bx + "px", top: by + "px" });
      if (S.badge._dots[0].animate && !S.badge._dotsOn) {
        S.badge._dotsOn = true;
        S.badge._dots.forEach((d, i) => d.animate([{ opacity: 0.25 }, { opacity: 1 }, { opacity: 0.25 }], { duration: 900, delay: i * 150, iterations: Infinity }));
      }
      wake();
      return true;
    }),

    // hint shows a small arrow near the pointer for a scroll. dir: up, down,
    // left, right (the way the page content moves under the wheel).
    hint: safe((dir) => {
      if (!build()) return false;
      clearTimeout(S.hintOff);
      const rot = { up: 0, right: 90, down: 180, left: 270 }[dir] || 0;
      const x = Math.max(4, Math.min((S.has ? S.x : innerWidth / 2) + 20, innerWidth - 32));
      const y = Math.max(4, Math.min((S.has ? S.y : innerHeight / 2) - 4, innerHeight - 32));
      imp(S.hint, { display: "block", left: x + "px", top: y + "px" });
      S.hint._arrow.style.setProperty("transform", "rotate(" + rot + "deg)", "important");
      if (S.hint.animate) S.hint.animate([{ opacity: 0, transform: "translateY(" + (dir === "up" ? 5 : dir === "down" ? -5 : 0) + "px)" }, { opacity: 1, transform: "none" }], { duration: 160, fill: "both" });
      S.hintOff = setTimeout(() => { try { S.hint.style.setProperty("display", "none", "important"); } catch (e) {} }, 800);
      wake();
      return true;
    }),

    // hide sets display:none (counted, so nested screenshot and snapshot
    // calls nest) and resolves after a frame so the capture that follows no
    // longer contains the overlay. rAF stalls in a hidden tab, hence the timer.
    hide: (() => {
      const f = () => {
        try {
          if (!S.host) return Promise.resolve(false);
          S.hidden++;
          S.host.style.setProperty("display", "none", "important");
        } catch (e) { return Promise.resolve(false); }
        return new Promise((resolve) => {
          let done = false;
          const fin = () => { if (!done) { done = true; resolve(true); } };
          requestAnimationFrame(() => requestAnimationFrame(fin));
          setTimeout(fin, 80);
        });
      };
      return f;
    })(),

    show: safe(() => {
      S.hidden = Math.max(0, S.hidden - 1);
      if (S.host && S.hidden === 0) S.host.style.setProperty("display", "block", "important");
      return true;
    }),

    // state is for tests and diagnostics only.
    state: safe(() => ({
      x: S.x, y: S.y, has: S.has,
      hosts: document.querySelectorAll("[" + ATTR + "]").length,
      display: S.host ? S.host.style.display : "",
      opacity: S.host ? S.host.style.opacity : "",
      typing: !!S.badge && S.badge.style.display !== "none",
      outline: !!S.hl && S.hl.style.display !== "none",
      hl: S.hl ? [S.hl.style.left, S.hl.style.top, S.hl.style.width, S.hl.style.height] : null,
      hint: !!S.hint && S.hint.style.display !== "none",
      ripples: S.ripples ? S.ripples.childElementCount : 0,
      moving: !!S.anim,
      px: S.ptr ? S.ptr.firstChild.getBoundingClientRect().x + 2.6 : 0,
      py: S.ptr ? S.ptr.firstChild.getBoundingClientRect().y + 2.6 : 0,
    })),

    // remove takes everything out of the page.
    remove: safe(() => {
      clearTimeout(S.idle); clearTimeout(S.typeOff); clearTimeout(S.hintOff);
      for (const old of document.querySelectorAll("[" + ATTR + "]")) old.remove();
      S.host = null; S.root = null; S.has = false; S.hidden = 0;
      return true;
    }),
  };

  Object.defineProperty(globalThis, "__bjCursor", { value: API, configurable: true, enumerable: false, writable: false });
})();
