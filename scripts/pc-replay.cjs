// Optional PC acceptance run for the loopback fixture in pc_e2e_test.go.
// No persistent profile, extension, user credentials, or external destinations.
if (process.argv.length !== 4 || process.argv[2] !== "--isolated-browser") {
  console.error("No browser started. Standalone browser tests require explicit opt-in.");
  process.exit(2);
}
const assert = require("node:assert/strict");
const { spawnSync } = require("node:child_process");
const path = require("node:path");
const { chromium } = require("playwright");

const origin = process.argv[3];
assert.match(origin, /^http:\/\/127\.0\.0\.1:[0-9]+$/);
const binary = path.resolve(__dirname, "../bin/kea");
const args = ["check", "ws", "-series", "ticker-v1", "-count", "40", "-p95-ms", "150", "-gain-ms", "20"];

function check(pair, expected) {
  const result = spawnSync(binary, args, { input: JSON.stringify(pair), encoding: "utf8", timeout: 5000 });
  assert.equal(result.status, expected === "within_target" ? 0 : 1, result.stderr);
  const report = JSON.parse(result.stdout);
  assert.equal(report.reason, expected);
  console.log(report);
}

async function replay(page, mode) {
  await page.goto(origin);
  return page.evaluate(async (mode) => {
    const price = document.querySelector("#price");
    const stream = new WebSocket("ws://" + location.host + "/feed");
    const samples = [];
    const next = (event) => new Promise((resolve, reject) => {
      stream.addEventListener(event, resolve, { once: true });
      stream.onerror = () => reject(new Error("local feed error"));
      stream.onclose = () => reject(new Error("local feed closed early"));
    });
    await next("open");
    try {
      // Send one message at a time. The same browser clock spans the
      // round trip and the next animation callback after the DOM update.
      for (let id = 1; id <= 40; id++) {
        const received = next("message");
        const start = performance.now();
        stream.send(String(id));
        const tick = JSON.parse((await received).data);
        if (mode === "delayed") await new Promise((resolve) => setTimeout(resolve, 50));
        if (!(mode === "stale" && id === 7)) price.textContent = String(tick.price);
        await new Promise(requestAnimationFrame);
        samples.push({
          seq: tick.seq,
          matched: price.textContent === String(1000 + id),
          latency_us: Math.round((performance.now() - start) * 1000),
        });
      }
    } finally {
      stream.close();
    }
    return { series: "ticker-v1", samples };
  }, mode);
}

async function main() {
  const browser = await chromium.launch({ channel: "chromium", headless: true });
  try {
    const page = await browser.newPage({ viewport: { width: 1280, height: 800 } });
    await page.route("**/*", (route) =>
      route.request().url() === origin + "/" ? route.continue() : route.abort());
    const baseline = await replay(page, "delayed");
    assert.equal(await page.locator("#price").innerText(), "1040");
    const stale = await replay(page, "stale");
    // A correct last frame alone would miss the stale seventh display.
    assert.equal(await page.locator("#price").innerText(), "1040");
    assert.deepEqual(stale.samples.filter((s) => !s.matched).map((s) => s.seq), [7]);
    check({ baseline, candidate: stale }, "display_mismatch");
    const candidate = await replay(page, "current");
    check({ baseline, candidate }, "within_target");
  } finally {
    await browser.close();
  }
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
