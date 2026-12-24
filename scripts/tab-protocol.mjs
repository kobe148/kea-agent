// No browser, account or network is needed to check the wire contract.
import assert from "node:assert/strict";
import { validReply } from "../extensions/chrome/protocol.mjs";

const s = { site: "local-tab", index: 0, count: 2, deadline: 301000, token: "a".repeat(26), next: { op: "inspect" } };
const base = { site: s.site, count: 2, deadline_ms: s.deadline, done: false };
const take = { ...base, index: 0, next: s.next };
const start = { ...take, secret: "b".repeat(26) };
const click = { op: "click", target: "button", label: "查看详情" };
const ack = { ...base, index: 1, next: click };
const ok = { code: "ok" };
const check = (op, reply, expected, body = ok) =>
  assert.equal(validReply(s, op, reply, body, 1000), expected);

check("connect", start, true);
for (const diff of [
  { site: "unbound.example" }, { secret: s.token }, { secret: "" }, { deadline_ms: 1000 },
  { count: 7 }, { count: 0 }, { index: 1 }, { done: true }, { deadline_ms: s.deadline + 1 },
  { next: click }, { next: { op: "inspect", target: "body" } }, { script: "" },
]) check("connect", { ...start, ...diff }, false);

check("take", take, true);
check("take", start, false);
check("take", { ...take, count: 4 }, false);
check("take", { ...take, deadline_ms: s.deadline - 1 }, false);
check("ack", ack, true);
for (const next of [
  { op: "inspect" }, { op: "arbitrary" }, { ...click, label: "提交" }, { ...click, target: "input" },
  { ...click, script: "ignored" }, { op: "sample", target: "body *" }, { op: "focus", target: ".token", label: "x" },
]) check("ack", { ...ack, next }, false);
check("ack", ack, false, { code: "denied" });
check("ack", { ...base, index: 1, done: true }, true, { code: "denied" });
s.index = 1;
s.next = click;
check("take", ack, true);
check("take", { ...ack, next: { ...click, label: "展开" } }, false);
check("ack", { ...base, index: 2, done: true }, true);
check("ack", { ...base, index: 2, done: true, next: click }, false);
console.log("PASS: scoped tab receipts, step order, expiry, labels, stop after failure");
