// The local port is operator-selected, not proof of a trusted service.
// Check instructions before displaying a step, then check the receipt
// again before sending even the first action to the bound document.
const selector = /^([.#][a-zA-Z_][a-zA-Z0-9_-]{0,62}|main|body|table|canvas|img|button|tr|article|\[role=(tab|row|table|grid|tablist)\]|\[data-testid=[a-zA-Z0-9_-]{1,52}\])$/;
const clickLabel = /^(显示延迟|查看详情|展开|收起|图表|概览|行情|明细|列表|历史记录|Overview|Chart|Details|Expand|Collapse|History|Markets)$/i;

function validAction(action, index) {
  if (!action || typeof action !== "object" || Object.keys(action).some(k => !["op", "target", "label"].includes(k)))
    return false;
  if (index === 0) return action.op === "inspect" && Object.keys(action).length === 1;
  const { op, target, label = "" } = action;
  if (typeof target !== "string" || !selector.test(target) || typeof label !== "string" ||
      label.trim() !== label || /[\p{Cc}\p{Cf}]/u.test(label) || new TextEncoder().encode(label).length > 72)
    return false;
  if (label && !["button", "[role=tab]"].includes(target)) return false;
  return op === "click" ? clickLabel.test(label) : ["count", "sample", "focus"].includes(op);
}

// Only a connect response may rotate the secret or set a deadline. Never
// let an acknowledgement skip a step or continue after a failed action.
export function validReply(s, op, result, observation, now = Date.now()) {
  if (!result || typeof result !== "object" || result.site !== s.site ||
      !Number.isSafeInteger(result.deadline_ms) || result.deadline_ms <= now ||
      !Number.isInteger(result.count) || result.count < 1 || result.count > 6 ||
      Object.keys(result).some(k => !["site","count","index","done","next","secret","deadline_ms"].includes(k)))
    return false;
  if (op === "connect") {
    return result.deadline_ms <= now + 300000 && typeof result.secret === "string" &&
      /^[A-Za-z0-9_-]{24,96}$/.test(result.secret) && result.secret !== s.token &&
      result.index === 0 && result.done === false && validAction(result.next, 0);
  }
  if (result.deadline_ms !== s.deadline || result.count !== s.count || "secret" in result) return false;
  if (op === "take")
    return result.index === s.index && result.done === false && validAction(result.next, s.index) &&
      JSON.stringify(result.next) === JSON.stringify(s.next);
  if (op !== "ack" || !observation || result.index !== s.index + 1 || result.index > s.count) return false;
  const done = observation.code !== "ok" || result.index === s.count;
  return result.done === done && (done ? !("next" in result) : validAction(result.next, result.index));
}
