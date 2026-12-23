// Values from the API are always text nodes, never HTML or executable code.
export const $ = selector => document.querySelector(selector);
export function el(tag, cls, ...children) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  node.append(...children.flat().filter(x => x != null));
  return node;
}

const glyphs = {
  flow: "M4 3h6v6H4zM14 15h6v6h-6zM14 3h6v6h-6zM10 6h4M7 9v6q0 3 3 3h4",
  tasks: "M9 5h12M9 12h12M9 19h12M3 5h1M3 12h1M3 19h1",
  approval: "M9 4H5v17h14V4h-4M9 2h6v4H9zM8 13l3 3 5-6",
  chart: "M3 3v18h18M8 16V9m5 7V5m5 11v-4",
  plus: "M12 5v14M5 12h14", close: "M6 6l12 12M18 6L6 18",
  signout: "M9 4H4v16h5M9 12h12m-5-5 5 5-5 5",
  refresh: "M20 10A8 8 0 1 0 20 15M20 4v6h-6",
  upload: "M12 16V3m-5 5 5-5 5 5M4 15v5h16v-5",
  eye: "M2 12Q12-4 22 12Q12 28 2 12ZM15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0",
  hide: "M3 3l18 18M6 6Q2 9 2 12Q9 22 16 18M10 5q7-1 12 7l-3 4",
  check: "M5 12l4 4 10-10", right: "M9 5l7 7-7 7", down: "M5 9l7 7 7-7",
  pause: "M8 5v14M16 5v14", resume: "M7 4v16l12-8z", stop: "M5 5h14v14H5z",
  copy: "M9 9h11v12H9zM15 6V3H4v12h2", download: "M12 3v13m-5-5 5 5 5-5M4 16v5h16v-5",
  time: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0M12 7v5l3 2",
  dot: "M20 12a8 8 0 1 1-16 0 8 8 0 1 1 16 0",
  warn: "M12 4l10 16H2zM12 10v4m0 3v.1",
  lock: "M5 10h14v11H5zM8 10V7a4 4 0 0 1 8 0v3M12 14v3",
  database: "M4 6a8 3 0 1 1 16 0 8 3 0 1 1-16 0v12a8 3 0 0 0 16 0V6M4 12a8 3 0 0 0 16 0",
  layers: "M2 7l10-5 10 5-10 5zM3 12l9 5 9-5M3 17l9 5 9-5",
  pulse: "M2 12h5l3-8 4 16 3-8h5", code: "M7 6l-6 6 6 6M17 6l6 6-6 6M14 3l-4 18",
  search: "M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0M15 15l6 6",
  shield: "M12 2l8 3v6q0 7-8 11-8-4-8-11V5zM8 12l3 3 5-6",
  branch: "M5 3v13m0-4q0-3 5-3h3q5 0 5-4M8 18a3 3 0 1 1-6 0 3 3 0 1 1 6 0M21 5a3 3 0 1 1-6 0 3 3 0 1 1 6 0",
};

function vector(tag, attributes) {
  const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [key, value] of Object.entries(attributes)) node.setAttribute(key, value);
  return node;
}
export function icon(name) {
  const svg = vector("svg", {class:"icon", viewBox:"0 0 24 24", "aria-hidden":"true"});
  svg.append(vector("path", {d:glyphs[name] || glyphs.dot}));
  return svg;
}
export function button(text, glyph, click, cls="btn") {
  const node = el("button", cls, glyph ? icon(glyph) : null, text);
  node.type = "button";
  node.addEventListener("click", click);
  return node;
}
export function action(title, glyph, click) {
  const b = button("", glyph, click, "icon-btn");
  b.title = title;
  b.setAttribute("aria-label", title);
  return b;
}
const names = {
  browser:"浏览器排查",
  perp_quality:"数据质量", perp_latency:"链路延迟", perp_reconcile:"账本核对", perp_position:"仓位核对",
  perp_trader:"收益归因", perp_risk:"风险检查", incident:"故障诊断", knowledge:"知识检索",
  reconcile:"金额对账", analytics:"数据分析", delivery:"交付检查", code_review:"Go 静态审查",
  agent_review:"外部审查", websocket:"WebSocket", redis:"Redis 诊断",
};
const states = {
  ready:"待执行", running:"运行中", paused:"已暂停", waiting:"待处理", approval:"待审批",
  done:"已完成", skipped:"上游阻断", blocked:"等待依赖", review:"需复核", cancelled:"已取消",
};
export const nameOf = skill => names[skill] || skill;
export const modeOf = mode => ({browser:"Chrome 标签页",example:"内置样例", export:"本地快照", live:"实时数据", external:"外部执行"})[mode] || "未标记";
export const symbols = skill => ({
  perp_quality:"shield",perp_reconcile:"database",perp_position:"layers",perp_trader:"chart",
  perp_risk:"shield",perp_latency:"pulse",analytics:"chart",knowledge:"search",incident:"approval",
  browser:"search",agent_review:"code",code_review:"code",delivery:"branch",redis:"database",websocket:"pulse",
})[skill] || "layers";
export const active = n => n.in_flight ? "running" : n.reason==="dependency_failed" ? "skipped" : n.status;
export const terminal = status => ["done","review","cancelled"].includes(status);
export const when = ms => new Date(ms).toLocaleString("zh-CN", {month:"2-digit",day:"2-digit",hour:"2-digit",minute:"2-digit",second:"2-digit",hour12:false});
export function money(usage) {
  const unknown = (usage.unpriced_attempts||0)+(usage.unsettled_plans||0)+(usage.unpriced_delegations||0);
  const usd = (usage.estimated_nano_usd || 0) / 1e9;
  if (!usd && unknown) return "待核算";
  return (usd && usd<0.000001 ? "<$0.000001" : "$"+usd.toLocaleString("en-US",{maximumFractionDigits:6,minimumFractionDigits:2})) + (unknown ? " + 待核算" : "");
}
export function badge(state) {
  return el("span","badge "+state,el("i",""),states[state] || state);
}
export function field(title, value, cls="") {
  return el("div","field "+cls,el("span","",title),el("strong","",String(value)));
}
export const code = value => el("pre","",JSON.stringify(value,null,2));
export function empty(title, description, extra=null, glyph="flow") {
  return el("div","empty",el("div","empty-art",icon(glyph)),el("h2","",title),el("p","",description),extra);
}

// Rank tasks in verified topological order. Measure the actual boxes after
// layout so zoom and CJK font differences keep edges attached to the nodes.
export function graph(tasks, selected, select) {
  const nodes = new Map(), ranks = new Map(), lanes = [];
  const svg = vector("svg", {class:"edges","aria-hidden":"true"});
  const tree = el("div","tree",svg);
  for (const n of tasks) {
    const depth = Math.max(0, ...n.needs.map(name=>1+ranks.get(name)));
    ranks.set(n.name,depth);
    if (!lanes[depth]) {
      lanes[depth] = el("div","lane");
      tree.append(lanes[depth]);
    }
    const node = el("button","node "+(selected===n.run_id ? "selected" : ""),
      el("span","node-title",icon(symbols(n.skill)),nameOf(n.skill)),
      el("span","node-foot",badge(active(n)),el("small","mono",n.name)));
    node.setAttribute("aria-pressed",String(selected===n.run_id));
    node.title = n.name+" · "+n.ref;
    node.onclick = () => select(n.run_id);
    lanes[depth].append(node);
    nodes.set(n.name,node);
  }
  const draw = () => {
    const base = tree.getBoundingClientRect();
    const vertical=getComputedStyle(tree).flexDirection==="column";
    svg.replaceChildren();
    for (const n of tasks) for (const parent of n.needs) {
      const a=nodes.get(parent).getBoundingClientRect(), b=nodes.get(n.name).getBoundingClientRect();
      const x=(vertical?a.left+a.width/2:a.right)-base.left;
      const y=(vertical?a.bottom:a.top+a.height/2)-base.top;
      const u=(vertical?b.left+b.width/2:b.left)-base.left;
      const v=(vertical?b.top:b.top+b.height/2)-base.top;
      const mid=vertical?(y+v)/2:(x+u)/2;
      const curve=vertical?[x,mid,u,mid]:[mid,y,mid,v];
      svg.append(vector("path",{d:["M",x,y,"C",...curve,u,v].join(" "),class:active(n)}),
        vector("circle",{cx:u-(vertical?0:1),cy:v-(vertical?1:0),r:3}));
    }
  };
  const observer = new ResizeObserver(draw);
  observer.observe(tree);
  return {element: el("div","viewport",tree), dispose:()=>observer.disconnect()};
}
