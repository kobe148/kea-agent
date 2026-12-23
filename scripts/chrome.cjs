// Optional developer test for the unpacked extension and the embedded UI.
// A private, disposable Chrome for Testing profile never touches an
// existing Chrome installation. Only the localhost demo page has access.
const { chromium } = require("playwright");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { once } = require("node:events");
const { spawn, execFileSync } = require("node:child_process");

async function until(check, label = "condition") {
  const deadline = Date.now() + 10000;
  do {
    const value = await check();
    if (value) return value;
    await new Promise((resolve) => setTimeout(resolve, 75));
  } while (Date.now() < deadline);
  throw Error("Timed out waiting for " + label);
}

// Chrome exposes a side panel separately from Playwright's ordinary page
// list. Address only the extension's own page over the temporary test pipe.
// There is no remote port, profile import or runtime debugger permission.
async function attachPanel(context, worker) {
  const dev = await context.browser().newBrowserCDPSession();
  const url = new URL("panel.html", worker.url()).href;
  const target = await until(
    async () => (await dev.send("Target.getTargets")).targetInfos.find((t) => t.type === "page" && t.url === url),
    "Kea side panel",
  );
  const { sessionId } = await dev.send("Target.attachToTarget", { targetId: target.targetId, flatten: false });
  let sequence = 0;
  async function evaluate(expression) {
    const id = ++sequence;
    const message = JSON.stringify({ id, method: "Runtime.evaluate", params: { expression, returnByValue: true } });
    return new Promise((resolve, reject) => {
      const done = () => {
        clearTimeout(timeout);
        dev.off("Target.receivedMessageFromTarget", receive);
      };
      const timeout = setTimeout(() => {
        done();
        reject(Error("Side panel timeout"));
      }, 4000);
      const receive = (event) => {
        if (event.sessionId !== sessionId) return;
        const data = JSON.parse(event.message);
        if (data.id !== id) return;
        done();
        if (data.error || data.result.exceptionDetails) reject(Error("Side panel failed"));
        else resolve(data.result.result.value);
      };
      dev.on("Target.receivedMessageFromTarget", receive);
      dev.send("Target.sendMessageToTarget", { sessionId, message }).catch((err) => {
        done();
        reject(err);
      });
    });
  }
  return {
    state: () =>
      evaluate(`({
      origin:document.querySelector("#site").textContent, paired:!!document.querySelector("#key").value,
      state:document.querySelector("#state").textContent, error:document.querySelector("#error").textContent,
      progress:document.querySelectorAll("#results article").length
    })`),
    async click(name) {
      assert(["execute", "allow", "stop"].includes(name));
      const ok = await evaluate(
        '(()=>{const el=document.getElementById("' +
          name +
          '");' +
          "if(!el.getClientRects().length || el.disabled)return false;el.click();return true;})()",
      );
      assert(ok, "button must be visible and enabled: " + name);
    },
    detach: () => dev.detach(),
  };
}

async function main() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "kea-chrome-"));
  const dir = path.join(root, "service"),
    bin = path.resolve("bin/kea"),
    ext = path.resolve("extensions/chrome");
  const manifest = JSON.parse(fs.readFileSync(path.join(ext, "manifest.json"), "utf8"));
  assert.deepEqual(manifest.host_permissions, ["http://127.0.0.1/*"]);
  assert.deepEqual(manifest.permissions.slice().sort(), [
    "activeTab",
    "scripting",
    "sidePanel",
    "storage",
    "tabGroups",
  ]);
  let service, context;
  try {
    execFileSync(bin, ["init", "-workflow-examples", "-browser-site", "portal.example", "-dir", dir]);
    const token = fs.readFileSync(path.join(dir, "owner.token"), "utf8").trim();
    service = spawn(bin, ["serve", "-workers", "2", "-addr", "127.0.0.1:0", "-dir", dir], {
      stdio: ["ignore", "pipe", "inherit"],
    });
    const base = (await once(service.stdout, "data"))[0].toString().match(/http:\/\/127\.0\.0\.1:\d+/)[0];
    context = await chromium.launchPersistentContext(path.join(root, "profile"), {
      channel: "chromium",
      headless: true,
      viewport: null,
      locale: "zh-CN",
      args: [
        "--disable-extensions-except=" + ext,
        "--load-extension=" + ext,
        "--disable-sync",
        "--disable-background-networking",
        "--host-resolver-rules=MAP portal.example ~NOTFOUND",
      ],
    });
    const worker = context.serviceWorkers()[0] || (await context.waitForEvent("serviceworker"));
    // This synthetic HTTPS host is fulfilled locally. It is intentionally
    // outside the extension's permissions. No site gesture is manufactured.
    await context.route("**/*", (route) => {
      const url = route.request().url();
      if (url.startsWith(base + "/")) return route.continue();
      if (url === "https://portal.example/")
        return route.fulfill({ contentType: "text/html", body: "<main>Private fixture</main>" });
      return route.abort();
    });
    const web = context.pages()[0];
    web.setDefaultTimeout(7500);
    await web.goto(base);
    const button = (name) => web.getByRole("button", { name, exact: true });
    await web.locator("#token").fill(token);
    await button("进入控制台").click();
    await web.waitForSelector('html[data-kea-extension="ready"]');
    // A same-profile session cookie reaches the newly opened lab page.
    // The app never exports it to a receipt, trace, URL or extension store.
    await context.addCookies([{ name: "lab", value: "synthetic-session", httpOnly: true, url: base }]);
    for (const scenario of [
      "success",
      "live-sample",
      "stop",
      "escape",
      "switch",
      "reload",
      "during-sample",
      "no-grant",
    ]) {
      const lab = scenario !== "no-grant";
      await button("排查网页").click();
      await web
        .locator("dialog select")
        .first()
        .selectOption(lab ? "local-tab" : "portal.example");
      if (scenario.endsWith("sample")) await web.locator("dialog select").last().selectOption("updates");
      const created = web.waitForResponse((res) => res.url() === base + "/v1/runs" && res.status() === 201);
      await button("生成配对码").click();
      const id = (await (await created).json()).task.id;
      const get = async () => {
        const response = await fetch(base + "/v1/runs/" + id, { headers: { Authorization: "Bearer " + token } });
        assert.equal(response.status, 200);
        const text = await response.text();
        assert(!text.includes("synthetic-session") && !text.includes(token));
        return JSON.parse(text);
      };
      const opened = context.waitForEvent("page");
      await button("打开排查窗口").click();
      const target = await opened;
      await target.waitForLoadState("domcontentloaded");
      if (lab) {
        assert.equal(target.url(), base + "/browser-lab");
        // Reload only before pairing. A reload after the grant must stop it.
        const nav = await target.reload();
        assert((await nav.request().allHeaders()).cookie.includes("lab=synthetic-session"));
      }
      const panel = await attachPanel(context, worker);
      const layout = await worker.evaluate(async () => {
        const [group] = await chrome.tabGroups.query({ title: "Kea 排查" });
        const wins = await chrome.windows.getAll({ windowTypes: ["normal"] });
        const [active] = await chrome.tabs.query({ active: true, windowId: group.windowId });
        return {
          n: wins.length,
          green: group.color === "green",
          grouped: active.groupId === group.id,
          focused: wins.some((w) => w.focused && w.id === group.windowId),
          readable: Boolean(active.url),
        };
      });
      assert.deepEqual(layout, { n: 2, green: true, grouped: true, focused: true, readable: lab });
      assert.equal((await get()).browser.phase, "issued");
      if (!lab) {
        await until(async () => (await panel.state()).state.includes("等待点击"), "ungranted tab");
        assert.equal((await panel.state()).paired, false);
      } else {
        await until(async () => (await panel.state()).paired, "one-use pairing code");
        assert.equal((await panel.state()).origin, base);
        await panel.click("allow");
        await until(async () => (await get()).browser?.phase === "active", "handshake");
        await until(async () => (await panel.state()).state.includes("已授权"), "step preview");
        if (scenario === "success") {
          assert(!(await target.locator("#latency").isVisible()));
          for (let i = 1; i <= 3; i++) {
            await panel.click("execute");
            await until(async () => (await panel.state()).progress === i, "observation " + i);
            if (i === 2) assert(await target.locator("#latency").isVisible());
          }
          await until(async () => (await get()).next.reason === "browser_observed", "verified evidence");
          assert((await panel.state()).state.includes("已解除连接"));
          const receipt = JSON.parse((await get()).task.steps[0].fact.values.observations);
          assert.deepEqual(
            receipt.map((o) => o.op),
            ["inspect", "click", "focus"],
          );
          assert.equal(receipt[2].metrics.covered, 0);
        } else if (scenario === "live-sample") {
          await panel.click("execute");
          await until(async () => (await panel.state()).progress === 1);
          // Set a deliberately small buffer only on this disposable fixture.
          // The live observer must still see new requests and DOM changes.
          await target.evaluate(() => performance.setResourceTimingBufferSize(1));
          await panel.click("execute");
          await until(async () => (await get()).browser?.in_flight);
          await target.evaluate(async () => {
            await new Promise((resolve) => setTimeout(resolve, 250));
            document.querySelector("main").append("synthetic update");
            await fetch("/healthz");
            await fetch("/not-found");
          });
          await until(async () => (await get()).next.reason === "browser_http_errors", "live failed request");
          const [, sample] = JSON.parse((await get()).task.steps[0].fact.values.observations);
          assert(sample.metrics.updates >= 1 && sample.metrics.requests >= 2 && sample.metrics.http_4xx === 1);
        } else {
          if (scenario === "stop") await panel.click("stop");
          if (scenario === "escape") await target.keyboard.press("Escape");
          if (scenario === "switch")
            await worker.evaluate(async () => {
              const [g] = await chrome.tabGroups.query({ title: "Kea 排查" });
              await chrome.tabs.create({ windowId: g.windowId, url: "about:blank" });
            });
          if (scenario === "reload") await target.reload();
          if (scenario === "during-sample") {
            await panel.click("execute");
            await until(async () => (await panel.state()).progress === 1);
            await panel.click("execute");
            await until(async () => (await get()).browser?.in_flight);
            await panel.click("stop");
          }
          await until(async () => (await get()).next.reason === "cancelled", "stop " + scenario);
          assert.equal((await get()).task.steps.length, 0);
          assert(!(await target.locator("#latency").isVisible()));
        }
      }
      await panel.detach();
      await worker.evaluate(async () => {
        const [g] = await chrome.tabGroups.query({ title: "Kea 排查" });
        await chrome.windows.remove(g.windowId);
      });
      await web.locator("#modal .icon-btn").click();
      console.log("PASS: Chrome " + scenario);
    }
  } finally {
    await context?.close();
    if (service?.exitCode === null && !service.signalCode) {
      service.kill();
      await once(service, "exit");
    }
    fs.rmSync(root, { recursive: true, force: true });
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
