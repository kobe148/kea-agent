import { bindDocument, probe, releaseDocument } from "./probe.js";

import { validReply } from "./protocol.mjs";

const $ = (id) => document.getElementById(id);
const actions = {
  inspect: "页面与请求概况",
  count: "统计可见元素",
  focus: "滚动并定位元素",
  sample: "观察 2 秒内的更新",
  click: "点击已确认的控件",
};
const names = {
  width: "宽度 px",
  height: "高度 px",
  overflow_px: "横向溢出 px",
  ttfb_ms: "首字节 ms",
  paint_ms: "首次内容绘制 ms",
  dom_ms: "DOM 就绪 ms",
  load_ms: "页面加载 ms",
  resources: "可见资源条数",
  requests: "Fetch / XHR 数",
  opaque: "状态不可见",
  http_4xx: "HTTP 4xx",
  http_5xx: "HTTP 5xx",
  slowest_ms: "最慢请求 ms",
  broken_images: "加载失败的图片",
  rows: "标准表格行",
  canvases: "Canvas 数",
  matches: "匹配数",
  visible: "可见数",
  updates: "DOM 变化数",
  elapsed_ms: "采样时长 ms",
  long_tasks: "长任务数",
  max_task_ms: "最长任务 ms",
  covered: "中心遮挡（1 为是）",
};
let current,
  starting = false,
  sourceTab,
  revision = 0,
  pairTimer;

function fail(text) {
  $("error").textContent = text;
}
function show(text) {
  $("state").textContent = text;
}
async function focused() {
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (!tab || tab.incognito || !tab.url)
    throw Error(
      "请在目标页点击右上角的拼图 → Kea，或按 ⌥ Option + ⇧ Shift + K（Windows / Linux 用 Alt + Shift + K）。",
    );
  return tab;
}
// Expiration clears the pending badge too. The group title labels the
// dedicated window and stays intact even when this capability is gone.
function forgetExpired(tabId) {
  chrome.storage.session.remove("tab-" + tabId).catch(() => {});
  chrome.action.setBadgeText({ tabId, text: "" }).catch(() => {});
}
async function init(id) {
  if (current || starting) return;
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (current || starting || !tab || (id && tab.id !== id)) return;
  const call = ++revision;
  clearTimeout(pairTimer);
  pairTimer = undefined;
  sourceTab = tab.id;
  $("step").hidden = true;
  $("results").replaceChildren();
  $("site").textContent = "当前标签页";
  $("key").value = "";
  $("error").textContent = "";
  $("pair").hidden = !tab.url || tab.incognito;
  $("info").textContent = "只允许当前文档。切换标签、跳转页面或关闭侧栏会停止。不会读取登录凭据。";
  const key = "tab-" + tab.id;
  const pending = (await chrome.storage.session.get(key))[key];
  if (current || starting || call !== revision) return;
  if (tab.incognito) {
    show("不支持无痕窗口");
    return;
  }
  if (tab.url) {
    show("等待授权");
    $("site").textContent = new URL(tab.url).origin;
  } else {
    // The requested host is supplied by the console. Without activeTab,
    // Chrome has not revealed the actual page's host or any page content.
    show("等待点击扩展图标");
    $("site").textContent = pending ? "申请排查 " + pending.site : "当前标签页";
    $("info").textContent =
      "请点 Chrome 右上角拼图 → Kea，或按 ⌥ Option + ⇧ Shift + K（Windows / Linux 用 Alt + Shift + K）。";
  }
  if (!pending) return;
  if (pending.expires <= Date.now()) {
    forgetExpired(tab.id);
    show("配对码已过期");
    throw Error("请在控制台重新生成配对码。");
  }
  if (tab.url) {
    if ((pending.site === "local-tab" ? pending.origin : "https://" + pending.site) !== $("site").textContent) {
      chrome.action.setBadgeText({ tabId: tab.id, text: "" }).catch(() => {});
      show("站点不匹配");
      throw Error("页面跳转到另一站点，已停止。");
    }
    $("key").value = new URL(pending.origin).port + "." + pending.code;
  }
  // Keep the pending indicator tied to the open panel and its expiry.
  chrome.action.setBadgeText({ tabId: tab.id, text: "待授权" }).catch(() => {});
  chrome.action.setBadgeBackgroundColor({ tabId: tab.id, color: "#12654f" }).catch(() => {});
  $("info").textContent +=
    " 配对截止 " + new Date(pending.expires).toLocaleTimeString("zh-CN", { hour12: false }) + "。";
  pairTimer = setTimeout(
    () => {
      if (current || starting || call !== revision || sourceTab !== tab.id) return;
      pairTimer = undefined;
      forgetExpired(tab.id);
      if (!$("key").value || $("key").value === new URL(pending.origin).port + "." + pending.code) {
        $("key").value = "";
        show("配对码已过期");
        fail("请在控制台重新配对，复制新码到这里。");
      }
    },
    Math.max(0, pending.expires - Date.now()),
  );
}

async function send(session, op, body) {
  const res = await fetch(session.origin + "/v1/browser/" + op, {
    method: "POST",
    credentials: "omit",
    redirect: "error",
    cache: "no-store",
    headers: { "Content-Type": "application/json", Authorization: "KeaTab " + session.token },
    body: JSON.stringify(body),
    signal: AbortSignal.any([session.abort.signal, AbortSignal.timeout(7000)]),
  });
  if (!res.ok) throw Error("配对失效、权限不足或任务状态已变化，请回控制台核对。");
  // Kea sends one small, uncompressed JSON receipt with a known length.
  const size = Number(res.headers.get("content-length"));
  if (!Number.isInteger(size) || size < 1 || size > 4096 || res.headers.has("content-encoding") ||
      res.headers.get("content-type") !== "application/json") throw Error("响应格式无效。");
  const result = await res.json();
  if (!validReply(session, op, result, body.observation)) throw Error("步骤、站点或授权期限不匹配。");
  return result;
}
function invalidate(s) {
  if (!s?.connected) return;
  // No ambient login or cookie is sent. If the service is down, expiry
  // still prevents a later automatic retry of an unacknowledged action.
  fetch(s.origin + "/v1/browser/stop", {
    method: "POST",
    credentials: "omit",
    redirect: "error",
    keepalive: true,
    headers: { "Content-Type": "application/json", Authorization: "KeaTab " + s.token },
    body: "{}",
  }).catch(() => {});
}
function stop(reason, complete = false) {
  const s = current;
  current = null;
  s?.abort.abort();
  clearTimeout(pairTimer);
  pairTimer = undefined;
  clearTimeout(s?.timeout);
  if (!complete) invalidate(s);
  if (s?.target)
    chrome.scripting
      .executeScript({ target: s.target, world: "ISOLATED", func: releaseDocument, args: [s.nonce] })
      .catch(() => {});
  const tabId = s?.tab ?? sourceTab;
  if (tabId) chrome.action.setBadgeText({ tabId, text: "" }).catch(() => {});
  $("step").hidden = true;
  $("stop").hidden = true;
  $("key").value = "";
  $("pair").hidden = complete;
  show(reason);
}
function update(result) {
  const s = current;
  if (!s) return;
  if (result.done) {
    stop("已完成 · 已解除连接", true);
    $("info").textContent = "已提交受限观测。请返回 Kea 控制台查看核验结果。";
    return;
  }
  s.next = result.next;
  s.index = result.index;
  show("已授权 · 第 " + (s.index + 1) + " / " + result.count + " 步");
  $("title").textContent = actions[s.next.op];
  $("target").textContent =
    [s.next.target, s.next.label].filter(Boolean).join(" · ") || "读取窗口尺寸、加载耗时和请求计数。";
  $("execute").textContent = s.next.op === "click" ? "确认点击「" + s.next.label + "」" : "执行这一步";
  $("step").hidden = false;
}
function report(o) {
  const box = document.createElement("article");
  const title = document.createElement("h2");
  title.textContent = actions[o.op] + " · " + o.code;
  box.append(title);
  if (o.op === "inspect" && o.metrics.resources >= 250)
    box.append(
      Object.assign(document.createElement("p"), {
        textContent: "历史记录可能受缓冲区限制，建议补做 2 秒实时采样。",
      }),
    );
  if (o.op === "sample" && o.code === "ok")
    box.append(
      Object.assign(document.createElement("p"), {
        textContent: "请求按页面采样期间完成的记录统计。DOM 更新最多观察前 100 个可见匹配项。",
      }),
    );
  for (const [key, n] of Object.entries(o.metrics)) {
    const row = document.createElement("div"),
      number = document.createElement("b");
    row.className = "row";
    number.textContent = n;
    row.append(names[key] || key, number);
    box.append(row);
  }
  $("results").prepend(box);
}
$("allow").onclick = async (event) => {
  if (!event.isTrusted || document.hidden || starting || current) return;
  starting = true;
  $("allow").disabled = true;
  fail("");
  try {
    const match = /^([1-9][0-9]{0,4})\.([A-Za-z0-9_-]{24,96})$/.exec($("key").value.trim());
    if (!match || Number(match[1]) > 65535) throw Error("请粘贴控制台生成的有效配对码。");
    const tab = await focused();
    if (tab.id !== sourceTab) throw Error("标签页已变化，请重新打开侧栏。");
    const origin = "http://127.0.0.1:" + match[1];
    const url = new URL(tab.url);
    if (url.origin !== $("site").textContent) throw Error("页面已跳转，请重新打开侧栏。");
    const lab = url.origin === origin && url.pathname === "/browser-lab";
    if (!lab && (url.protocol !== "https:" || url.port)) throw Error("仅支持授权的 HTTPS 站点或本机演练页。");
    const s = (current = {
      tab: tab.id,
      window: tab.windowId,
      origin,
      site: lab ? "local-tab" : url.hostname,
      nonce: crypto.randomUUID(),
      token: match[2],
      abort: new AbortController(),
    });
    $("key").value = "";
    $("stop").hidden = false;
    $("pair").hidden = true;
    $("results").replaceChildren();
    const [doc] = await chrome.scripting.executeScript({
      target: { tabId: s.tab, frameIds: [0] },
      world: "ISOLATED",
      func: bindDocument,
      args: [url.origin, s.nonce, lab],
    });
    if (current !== s) return;
    if (!doc?.result || !doc.documentId) throw Error("未能绑定当前可见文档。");
    s.target = { tabId: s.tab, documentIds: [doc.documentId] };
    const handshake = await send(s, "connect", { site: s.site });
    if (current !== s) return;
    s.token = handshake.secret;
    s.count = handshake.count;
    s.deadline = handshake.deadline_ms;
    s.connected = true;
    clearTimeout(pairTimer);
    $("info").textContent =
      "已绑定此文档。切换标签、跳转、关闭侧栏或按 Esc 会停止。点击可能触发网站自己的请求，请核对目标。";
    s.timeout = setTimeout(() => stop("连接已到期"), Math.max(0, handshake.deadline_ms - Date.now()));
    await chrome.storage.session.remove("tab-" + s.tab);
    if (current !== s) return;
    $("site").textContent = url.origin;
    chrome.action.setBadgeText({ tabId: s.tab, text: "进行中" }).catch(() => {});
    update(handshake);
  } catch (err) {
    if (current) stop("已停止");
    if (err.name !== "AbortError") fail(err.message);
  } finally {
    starting = false;
    $("allow").disabled = false;
  }
};

$("execute").onclick = async (event) => {
  if (!event.isTrusted || document.hidden) return;
  const s = current;
  if (!s || !s.next || $("execute").disabled) return;
  $("execute").disabled = true;
  try {
    await send(s, "take", { index: s.index });
    if (current !== s) return;
    const tab = await focused();
    if (current !== s) return;
    if (tab.id !== s.tab || tab.windowId !== s.window || document.hidden || Date.now() >= s.deadline)
      throw Error("标签页已变化或授权已到期。");
    const [result] = await chrome.scripting.executeScript({
      target: s.target,
      world: "ISOLATED",
      func: probe,
      args: [s.nonce, s.next],
    });
    if (current !== s) return;
    if (!result?.result) throw Error("页面已改变或采样已中止。");
    const next = await send(s, "ack", { index: s.index, observation: result.result });
    if (current !== s) return;
    report(result.result);
    update(next);
  } catch (err) {
    if (current === s) {
      stop("已停止，不会自动重试");
      fail(err.message);
    }
  } finally {
    $("execute").disabled = false;
  }
};
$("stop").onclick = () => stop("已停止");
chrome.tabs.onActivated.addListener(({ tabId, windowId }) => {
  if (current && windowId === current.window && tabId !== current.tab) stop("标签页已切换，已停止");
});
chrome.tabs.onUpdated.addListener((id, change) => {
  if (current && id === current.tab && (change.status === "loading" || change.url)) {
    stop("页面已跳转，已停止");
    return;
  }
  // Chrome clears tab-specific badges when a navigation commits. The panel
  // can open before the target loads. Refresh only that tab's pending UI.
  if (pairTimer && !current && !starting && id === sourceTab && change.status === "complete")
    init(id).catch((e) => fail(e.message));
});
chrome.tabs.onRemoved.addListener((id) => {
  if (current && id === current.tab) stop("标签页已关闭");
});
window.addEventListener("pagehide", () => stop("已停止"));
document.addEventListener("visibilitychange", () => {
  if (document.hidden && current) stop("侧栏已隐藏，已停止");
});
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") stop("已停止");
});
chrome.runtime.onMessage.addListener((message, sender) => {
  if (sender.id !== chrome.runtime.id) return;
  if (
    current &&
    sender.tab?.id === current.tab &&
    sender.frameId === 0 &&
    message.op === "stop" &&
    message.nonce === current.nonce
  )
    stop("已停止");
  if (!sender.tab && message.op === "refresh" && !current) init(message.tabId).catch((e) => fail(e.message));
});
init().catch((e) => fail(e.message));
