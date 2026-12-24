// These functions execute in Chrome's isolated world, top frame only. No
// cookie, form value, page source, network URL or response body is exported.
// Binding a document is deliberately separate from sampling or interacting.
export function bindDocument(origin, nonce, lab) {
  if (
    location.origin !== origin ||
    (lab && location.pathname !== "/browser-lab") ||
    document.visibilityState !== "visible" ||
    window !== window.top
  )
    return false;
  globalThis.keaDocument?.abort();
  const controller = new AbortController();
  const abort = () => controller.abort();
  globalThis.keaDocument = { nonce, href: location.href, signal: controller.signal, abort };
  const opts = { signal: controller.signal };
  for (const ev of ["pagehide", "hashchange", "popstate"]) window.addEventListener(ev, abort, opts);
  document.addEventListener(
    "visibilitychange",
    () => {
      if (document.hidden) abort();
    },
    opts,
  );
  document.addEventListener(
    "keydown",
    (event) => {
      if (event.isTrusted && event.key === "Escape") {
        abort();
        chrome.runtime.sendMessage({ op: "stop", nonce }).catch(() => {});
      }
    },
    { ...opts, capture: true },
  );
  return true;
}
export function releaseDocument(nonce) {
  if (globalThis.keaDocument?.nonce === nonce) {
    globalThis.keaDocument.abort();
    delete globalThis.keaDocument;
  }
}

export async function probe(nonce, action) {
  const guard = globalThis.keaDocument;
  const valid = () =>
    guard?.nonce === nonce &&
    !guard.signal.aborted &&
    location.href === guard.href &&
    document.visibilityState === "visible" &&
    window === window.top;
  if (!valid()) return null;
  const op = action.op;
  const fail = (code) => ({ op, code, metrics: {} });
  const success = (metrics) => (valid() ? { op, code: "ok", metrics } : null);
  const ms = (n) => Math.max(0, Math.min(10000000, Math.round(n || 0)));
  // Aggregate entries in place. Only counts and durations leave the page.
  // Sampling uses a live observer, so a full resource-timing buffer cannot
  // make all new requests look like a quiet period. Never clear that buffer.
  const network = { resources: 0, requests: 0, opaque: 0, http_4xx: 0, http_5xx: 0, slowest_ms: 0 };
  function record(e) {
    network.resources++;
    if (e.initiatorType !== "fetch" && e.initiatorType !== "xmlhttprequest") return;
    network.requests++;
    network.slowest_ms = Math.max(network.slowest_ms, ms(e.duration));
    if (!e.responseStatus) network.opaque++;
    if (e.responseStatus >= 400 && e.responseStatus < 500) network.http_4xx++;
    if (e.responseStatus >= 500 && e.responseStatus < 600) network.http_5xx++;
  }
  if (op === "inspect") {
    const navigation = performance.getEntriesByType("navigation")[0];
    for (const e of performance.getEntriesByType("resource")) record(e);
    const root = document.documentElement;
    return success({
      width: innerWidth,
      height: innerHeight,
      overflow_px: ms(root.scrollWidth - root.clientWidth),
      ttfb_ms: ms(navigation?.responseStart),
      dom_ms: ms(navigation?.domContentLoadedEventEnd),
      load_ms: ms(navigation?.loadEventEnd),
      paint_ms: ms(performance.getEntriesByName("first-contentful-paint")[0]?.startTime),
      ...network,
      broken_images: Array.from(document.images).filter((i) => i.complete && i.currentSrc && !i.naturalWidth)
        .length,
      rows: document.querySelectorAll("tr,[role=row]").length,
      canvases: document.querySelectorAll("canvas").length,
    });
  }
  const target = action.target;
  // Keep the same grammar as the Go allowlist. Never evaluate a page-provided
  // selector or expose an arbitrary script or an attribute-reading API.
  if (
    !/^([.#][a-zA-Z_][a-zA-Z0-9_-]{0,62}|main|body|table|canvas|img|button|tr|article|\[role=(tab|row|table|grid|tablist)\]|\[data-testid=[a-zA-Z0-9_-]{1,52}\])$/.test(
      target,
    )
  )
    return fail("denied");
  const found = document.querySelectorAll(target);
  if (found.length > 5000) return fail("unavailable");
  const candidates = Array.from(found);
  const matches = candidates.filter(
    (node) =>
      !node.closest("form,input,textarea,select,[contenteditable],iframe,object,embed") &&
      (!action.label || (node.matches("button,[role=tab]") && node.innerText.trim() === action.label)),
  );
  if (!matches.length) return fail("missing");
  const visible = matches.filter(
    (node) =>
      node.checkVisibility?.({ checkOpacity: true, checkVisibilityCSS: true }) !== false &&
      node.getClientRects().length > 0 &&
      node.getBoundingClientRect().width > 0 &&
      node.getBoundingClientRect().height > 0,
  );
  if (!visible.length) return fail("hidden");
  const stats = { matches: matches.length, visible: visible.length };
  if (op === "count") return success(stats);
  if (op === "sample") {
    let updates = 0,
      longTasks = 0,
      maximum = 0;
    const start = performance.now();
    const observer = new MutationObserver((records) => {
      updates = Math.min(10000000, updates + records.length);
    });
    for (const node of visible.slice(0, 100))
      observer.observe(node, { subtree: true, childList: true, characterData: true });
    const accept = (entries) => {
      for (const e of entries) {
        if (e.entryType === "resource") record(e);
        if (e.entryType === "longtask") {
          longTasks++;
          maximum = Math.max(maximum, e.duration);
        }
      }
    };
    const perf = new PerformanceObserver((list) => accept(list.getEntries()));
    perf.observe({ type: "resource" });
    if (PerformanceObserver.supportedEntryTypes.includes("longtask")) perf.observe({ type: "longtask" });
    await new Promise((resolve) => {
      const finish = () => {
        clearTimeout(timer);
        guard.signal.removeEventListener("abort", finish);
        resolve();
      };
      const timer = setTimeout(finish, 2000);
      guard.signal.addEventListener("abort", finish, { once: true });
    });
    observer.disconnect();
    accept(perf.takeRecords());
    perf.disconnect();
    if (!valid()) return null;
    if (visible.slice(0, 100).some((n) => !n.isConnected)) return fail("unavailable");
    return success({
      ...stats,
      ...network,
      updates,
      elapsed_ms: ms(performance.now() - start),
      long_tasks: longTasks,
      max_task_ms: ms(maximum),
    });
  }
  if (matches.length !== 1) return fail("ambiguous");
  const node = visible[0];
  if (!(node instanceof HTMLElement)) return fail("denied");
  if (op === "focus") node.scrollIntoView({ block: "center", inline: "nearest", behavior: "instant" });
  const box = node.getBoundingClientRect();
  const center =
    op === "focus"
      ? document.elementFromPoint(
          (Math.max(box.left, 0) + Math.min(box.right, innerWidth)) / 2,
          (Math.max(box.top, 0) + Math.min(box.bottom, innerHeight)) / 2,
        )
      : document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
  const covered = !center || !node.contains(center);
  if (op === "focus") {
    // The Web Animations API restores the original outline without changing
    // the page stylesheet, replacing text or leaving a persistent overlay.
    const highlight = node.animate([{ outline: "3px solid #16ad89" }, { outline: "3px solid #16ad8900" }], {
      duration: 1800,
    });
    guard.signal.addEventListener("abort", () => highlight.cancel(), { once: true });
    return success({
      ...stats,
      width: ms(box.width),
      height: ms(box.height),
      covered: Number(covered),
      overflow_px: ms(node.scrollWidth - node.clientWidth),
    });
  }
  if (op === "click") {
    // Only reviewed, non-submitting navigation controls. Never click a
    // link, a form, a hidden/covered target or a transaction control.
    if (covered) return fail("covered");
    if (
      !["button", "[role=tab]"].includes(target) ||
      !action.label ||
      !/^(显示延迟|查看详情|展开|收起|图表|概览|行情|明细|列表|历史记录|Overview|Chart|Details|Expand|Collapse|History|Markets)$/i.test(
        action.label,
      ) ||
      !node.matches('button[type="button"],div[role="tab"],span[role="tab"],li[role="tab"]') ||
      // A role alone does not neutralize a label, link or native command.
      node.closest("a,label,summary,form,[inert],[disabled],[aria-disabled=true],[popovertarget],[command],[commandfor]") ||
      (node instanceof HTMLButtonElement && (node.form || node.type !== "button")) ||
      !valid()
    )
      return fail("denied");
    node.click();
    return success(stats);
  }
  return fail("denied");
}
