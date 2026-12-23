import { $,el,icon,button,action,badge,code,empty,field,graph,nameOf,symbols,active,terminal,when,money,modeOf } from "./ui.js";

const tabs={flow:"工作流",tasks:"单任务",approval:"审批中心",chart:"用量统计"};
const dialog=$("#modal"), content=$("#content");
const label = (skill,count) => skill==="perp_quality" && count===6 ? "永续数据核验" :
  skill==="incident" && count===2 ? "故障排查与审批" : nameOf(skill)+" · "+count+" 个节点";
let auth, page, opened, selected, detail, timer, stamp, serial=0, toastTimer;
let dispose, stream, cursor, streamingID, lastView;

// Credentials are held by this document only. A response from a prior
// session can never be displayed after an account switch.
async function request(path,{raw,method="GET",key,signal,as="json"}={}) {
  const current=auth;
  if (!current) throw new DOMException("","AbortError");
  const headers={Authorization:"Bearer "+current.token};
  if (key) headers["Idempotency-Key"]=key;
  if (raw) headers["Content-Type"]="application/json";
  const response=await fetch("/v1/"+path,{method,headers,body:raw,cache:"no-store",
    credentials:"omit",redirect:"error",signal:signal || current.abort.signal});
  if (current!==auth) throw new DOMException("","AbortError");
  if (!response.ok) {
    const message=({400:"输入格式不正确，请核对字段与依赖。",401:"令牌无效或已失效。",403:"当前身份没有该操作权限。",
      404:"记录不存在或访问权限已变更。",409:"状态已更新，请刷新后重试。",429:"服务繁忙或配额已满，请稍后重试。"})[response.status];
    if (response.status===401) logout(message);
    throw Object.assign(new Error(message || "读取失败，请核对服务和检查点。"),{status:response.status});
  }
  const result=as==="response"?response:await response.json();
  if (current!==auth) throw new DOMException("","AbortError");
  return result;
}
const post=(path,body,key)=>request(path,{method:"POST",raw:typeof body==="string"?body:JSON.stringify(body),key});
function notice(text) {
  clearTimeout(toastTimer);
  $("#toast").textContent=text;
  $("#toast").hidden=false;
  toastTimer=setTimeout(()=>$("#toast").hidden=true,4000);
}
function describe(e) {
  return e.status?e.message:"无法完成请求，请检查本地服务。";
}
function closeStream() {
  stream?.abort();
  stream=null;
  streamingID="";
  cursor=0;
}
function logout(message="") {
  auth?.abort.abort();
  auth=null;
  ++serial;
  clearTimeout(timer);
  closeStream();
  dispose?.();
  dispose=null;
  stamp=lastView=null;
  page=opened=selected="";
  dialog.close();
  dialog.replaceChildren();
  for (const id of ["#recent","#account","#content","#top-actions","#nav","#page-title","#toast"]) $(id).replaceChildren();
  $("#toast").hidden=true;
  $("#shell").hidden=true;
  $("#entry").hidden=false;
  $("#token").value="";
  $("#file").value="";
  $("#token").type="password";
  $("#show").replaceChildren(icon("eye"));
  $("#show").setAttribute("aria-label","显示令牌");
  $("#login-error").textContent=message;
}
window.addEventListener("pagehide",()=>logout());
$("#show").replaceChildren(icon("eye"));
$("#show").onclick=()=>{
  const hidden=$("#token").type==="password";
  $("#token").type=hidden?"text":"password";
  $("#show").replaceChildren(icon(hidden?"hide":"eye"));
  $("#show").setAttribute("aria-label",hidden?"隐藏令牌":"显示令牌");
};
$("#choose").replaceChildren(icon("upload"),"选择令牌文件");
$("#choose").onclick=()=>$("#file").click();
$("#file").onchange=async event=>{
  const file=event.target.files[0];
  if (!file) return;
  event.target.value="";
  if (file.size>514) { $("#login-error").textContent="请选择小于 515 字节的令牌文件。";return; }
  try {
    const value=await file.text();
    if (auth) return;
    $("#token").value=value.trim();
    $("#login-error").textContent="";
  } catch { $("#login-error").textContent="无法读取令牌文件。"; }
};
$("#login").onsubmit=async e=>{
  e.preventDefault();
  const token=$("#token").value.trim();
  if (auth || !token) return;
  const submit=$("#login button[type=submit]");
  submit.disabled=true;
  const current=auth={token,abort:new AbortController()};
  $("#token").value="";
  try {
    current.session=await request("session");
    if (auth!==current) return;
    $("#entry").hidden=true;
    $("#shell").hidden=false;
    const {actor,tenant}=current.session.owner;
    $("#account").replaceChildren(el("span","avatar",actor[0].toUpperCase()),
      el("div","identity",el("b","",actor),el("small","",tenant)),action("退出登录","signout",()=>logout()));
    navigate(current.session.can_approve && !current.session.read.length?"approval":"flow");
  } catch (err) {
    if (auth===current) logout(describe(err));
  } finally { submit.disabled=false; }
};

function navigate(next,id="") {
  if (!auth) return;
  closeStream();
  page=next;
  opened=id;
  selected="";
  detail="执行轨迹";
  stamp=null;
  lastView=null;
  content.replaceChildren(el("p","muted","正在读取…"));
  $("#nav").replaceChildren(...Object.entries(tabs).map(([key,text])=>{
    const btn=button(text,key,()=>navigate(key),"nav-btn"+(key===page?" current":""));
    if (key===page) btn.setAttribute("aria-current","page");
    return btn;
  }));
  $("#page-title").replaceChildren(el("b","",tabs[page]),el("span","connected",el("i",""),"本地服务"));
  const controls=[action("刷新","refresh",()=>refresh(true))];
  if ((page==="flow" || page==="tasks") && auth.session.read.some(g=>g.skill==="browser"))
    controls.push(button("排查网页","search",()=>pairDialog()));
  if ((page==="flow" || page==="tasks") && auth.session.read.length)
    controls.push(button(page==="flow"?"新建工作流":"新建任务","plus",createDialog,"primary"));
  $("#top-actions").replaceChildren(...controls);
  window.scrollTo(0,0);
  refresh();
}

function schedule(ms) {
  clearTimeout(timer);
  timer=setTimeout(()=>refresh(),ms);
}
document.addEventListener("visibilitychange",()=>{
  if (document.hidden) { clearTimeout(timer);closeStream(); }
  else if (auth?.session) refresh(true);
});

// The selected run uses the durable SSE cursor. The slower snapshot poll
// also picks up sibling completions, approvals and work from other clients.
async function observe(node) {
  if (!node || node.status!=="ready" || document.hidden) {closeStream();return;}
  if (streamingID===node.run_id && stream) return;
  if (streamingID!==node.run_id) closeStream();
  streamingID=node.run_id;
  const own=stream=new AbortController();
  try {
    const response=await fetch("/v1/runs/"+node.run_id+"/events",{
      headers:{Authorization:"Bearer "+auth.token,"Last-Event-ID":String(cursor)},
      signal:own.signal,redirect:"error",cache:"no-store",credentials:"omit"});
    if (response.status===401 && own===stream) {logout("令牌已失效。");return;}
    if (!response.ok || own!==stream) return;
    const reader=response.body.pipeThrough(new TextDecoderStream()).getReader();
    let buffer="";
    while (own===stream) {
      const {value,done}=await reader.read();
      if (done || own!==stream) break;
      buffer+=value;
      const frames=buffer.split("\n\n");
      buffer=frames.pop();
      for (const frame of frames) {
        const line=frame.split("\n").find(x=>x.startsWith("data: "));
        if (!line) continue;
        const record=JSON.parse(line.slice(6));
        cursor=record.seq;
        const live=$("#live-event");
        if (live) live.textContent="事件 "+cursor+" · "+record.event.kind;
        if (["step.committed","run.halted","run.cancelled"].includes(record.event.kind)) schedule(180);
      }
    }
  } catch { /* HTTP snapshots remain available if the stream disconnects. */ }
  finally { if (own===stream) stream=null; }
}

function recent(list) {
  const group=page==="flow";
  const visible=group || page==="tasks";
  $("#recents-label").hidden=!visible;
  $("#recent").hidden=!visible;
  if (!visible) return;
  $("#recent").replaceChildren(...list.map(item=>{
    const title=group?label(item.first_skill,item.tasks):nameOf(item.skill);
    const b=button("",null,()=>navigate(page,item.id),"recent-btn"+(item.id===opened?" current":""));
    b.replaceChildren(el("span","",title),el("small","",when(item.created_ms).slice(0,-3)," · ",item.id.slice(0,6)));
    b.title=title+" · "+item.id;
    return b;
  }));
}

async function refresh(force=false) {
  if (!auth?.session) return;
  clearTimeout(timer);
  const id=++serial;
  let delay=12000;
  try {
    if (force) auth.session=await request("session");
    if (id!==serial) return;
    if (page==="chart" || page==="approval") {
      recent([]);
      const data=await request(page==="chart"?"metrics":"approvals");
      if (id!==serial) return;
      const mark=JSON.stringify(data);
      if (force || mark!==stamp) {
        dispose?.();
        content.replaceChildren(page==="chart"?metrics(data):offers(data));
        stamp=mark;
      }
      delay=page==="approval"?4000:12000;
      return;
    }
    const group=page==="flow", prefix=group?"workflows":"runs";
    const list=await request(prefix);
    if (id!==serial) return;
    if (!opened) opened=list[0]?.id || "";
    recent(list);
    if (!opened) {
      content.replaceChildren(welcome(group));
      delay=5000;
      return;
    }
    const item=await request(prefix+"/"+opened);
    if (id!==serial) return;
    const node=group?(item.tasks.find(n=>n.run_id===selected) ||
      item.tasks.find(n=>["approval","waiting","review"].includes(n.status)) || item.tasks[0]):
      {run_id:item.task.id,status:item.next.status};
    selected=node.run_id;
    const mark=JSON.stringify([item,selected,detail]);
    if (force || mark!==stamp) {
      const run=group?await request("runs/"+selected):item;
      if (id!==serial) return;
      const trace=await request("runs/"+selected+"/replay");
      if (id!==serial) return;
      // A read raced a worker. Retry the snapshot instead of combining
      // a new receipt with an old decision in the detail pane.
      if (trace.version!==run.version || group && node.event_checksum!==trace.event_checksum) {
        delay=160;
        return;
      }
      lastView={item,run,trace,group};
      showDetail();
      stamp=mark;
    }
    observe(node);
    const state=group?item.status:item.next.status;
    delay=terminal(state)?12000:(state==="paused" || state==="waiting" || state==="approval"?2800:1250);
  } catch(err) {
    if (id!==serial || err.name==="AbortError") return;
    stamp=lastView=null;
    closeStream();
    dispose?.();
    content.replaceChildren(empty("暂时无法显示",describe(err),button("重新读取","refresh",()=>navigate(page)),"warn"));
    delay=8000;
  } finally {
    if (id===serial && auth && !document.hidden) schedule(delay);
  }
}

function copyID(id) {
  const copy=action("复制完整 ID","copy",async()=>{
    try {await navigator.clipboard.writeText(id);notice("已复制 ID");}
    catch {notice("无法访问剪贴板，请手动复制 ID。");}
  });
  const label=el("span","mono",id.slice(0,8));
  label.title=id;
  return el("span","id",label,copy);
}

function welcome(group) {
  if (!auth.session.read.length) return empty("暂无可读任务","可在审批中心查看授权范围内的待处理提案。",button("打开审批中心","approval",()=>navigate("approval")),"lock");
  if (!group) return empty("还没有单任务","使用已授权的技能执行一次检查，随后可以查看完整轨迹。",
    button("创建单任务","plus",createDialog,"primary"),"tasks");
  const entries=templates().filter(t=>allowed(t.body));
  return el("section","start",el("h1","","开始一个工作流"),el("p","muted","从可用模板开始，或按需要定义节点和依赖。"),
    el("div","template-grid",entries.map(t=>{
      const b=button("",null,()=>createDialog(null,t.key),"template");
      b.replaceChildren(el("span","template-icon",icon(t.icon)),el("h3","",t.title),el("p","",t.note),
        el("span","link","查看配置",icon("right")));
      return b;
    })),button("自定义工作流","code",()=>createDialog(null,"custom")));
}

function showDetail() {
  const {item,run,trace,group}=lastView;
  const chosen=group?item.tasks.find(n=>n.run_id===run.task.id):null;
  const prev=$("#content .viewport"), dx=prev?.scrollLeft||0, dy=prev?.scrollTop||0;
  const prevPane=$(".pane-body")?.scrollTop||0;
  dispose?.();
  const status=group?item.status:run.next.status;
  const title=group?label(item.tasks[0].skill,item.tasks.length):nameOf(run.task.input.skill);
  const subtitle=group?[...new Set(item.tasks.map(n=>n.ref))].join(" · "):run.task.input.ref;
  const heading=el("div","heading",
    el("div","heading-text",el("div","title",el("h1","",title),badge(status)),
      el("div","meta",copyID(opened),el("span","ref",subtitle),when(item.created_ms))),
    commands(item,group,status));
  if (group && item.origin) {
    const source=item.origin;
    const text=source.kind==="event"?"事件触发":"定时投递 · "+source.slot_utc;
    heading.querySelector(".heading-text").append(el("div","meta",text+" · "+source.name));
  }
  const panel=details(run,trace,chosen,group && status==="paused");
  if (!group) {
    content.replaceChildren(heading,el("div","single",
      el("section","box info",el("h2","","任务信息"),field("技能",run.task.input.skill),
      field("来源",modeOf(run.task.data_mode)),field("执行次数",run.attempts),field("已预留",run.reserved_units+" 单元"),
      field("截止时间",when(run.deadline_ms)),el("h3","","业务输入"),code(run.task.input)),panel));
    return;
  }
  const usage={};
  for(const n of item.tasks) for(const [k,v] of Object.entries(n.usage)) usage[k]=(usage[k]||0)+v;
  const count=item.tasks.filter(n=>n.status==="done").length;
  const stats=el("div","stats",
    field("已完成节点",count+" / "+item.tasks.length),
    field("执行中",item.in_flight),field("预留单元",item.reserved_units),
    field("已知 Token",usage.input_tokens+usage.output_tokens),
    field("预估费用",money(usage)));
  const choose=id=>{
    if (id===selected) return;
    selected=id;
    detail="执行轨迹";
    closeStream();
    refresh(true).then(()=>{
      if (window.innerWidth<=1080) $(".details")?.scrollIntoView({block:"start"});
    });
  };
  const dag=graph(item.tasks,selected,choose);
  dispose=dag.dispose;
  const titlebar=el("div","box-title",el("h2","","任务依赖"),el("span","muted",
    item.tasks.some(n=>active(n)==="skipped")?
      item.tasks.filter(n=>active(n)==="review").length+" 项复核 · "+item.tasks.filter(n=>active(n)==="skipped").length+" 项阻断":
      item.tasks.length+" 个节点"));
  const diagram=el("section","box diagram",titlebar,dag.element);
  const table=el("section","box results",el("div","box-title",el("h2","","节点结果"),el("span","muted","按依赖顺序排列")),
    item.tasks.map(n=>{
      const b=button("",null,()=>choose(n.run_id),"result"+(n.run_id===selected?" selected":""));
      b.replaceChildren(el("span","result-name",icon(symbols(n.skill)),nameOf(n.skill)),badge(active(n)),
        el("span","mono result-code",n.reason||n.name),el("small","",n.steps+" 步"),icon("right"));
      return b;
    }));
  content.replaceChildren(heading,stats,el("div","workspace",el("div","left-column",diagram,table),panel));
  dag.element.scrollTo(dx,dy);
  $(".pane-body").scrollTop=prevPane;
}

const reasons={
  dependency_failed:"上游未通过，已停止本分支，未调用工具。",await_dependencies:"等待所有上游任务通过。",
  browser_disconnected:"Chrome 会话已到期。为防止重复点击，系统不会重试。",cancelled:"本次任务已取消。",expired:"已超过任务截止时间。",source_changed:"数据版本已变化，请新建任务。",
  external_outcome_unknown:"外部执行结果未知，未自动重试。请由受信任的操作员核实进程。",access_denied:"资源授权已撤销。",
  timeout:"调用超时，请核对执行记录。",budget_exhausted:"预留预算不足，未发起下一步调用。",
  invalid_evidence:"返回内容未通过证据校验。",unavailable:"工具不可用，未采用未经核实的结果。",
};
const processNames={not_started:"未启动",reserved:"已预留",launching:"启动中",running:"运行中",exited:"已退出",unknown:"退出未知",operator_confirmed:"人工确认退出"};
const workspaceNames={none:"未申请",allocating:"申请中",allocated:"已分配",released:"已回收",cleanup_failed:"回收失败",allocation_failed:"申请失败",manual_check:"人工检查"};

function details(run,trace,node,paused) {
  const next=run.next;
  const head=el("div","detail-head",el("div","title",el("span","node-symbol",icon(symbols(run.task.input.skill))),
    el("h2","",nameOf(run.task.input.skill)),badge(node?active(node):next.status)),
    el("div","meta",copyID(run.task.id),el("span","",modeOf(run.task.data_mode)),el("span","",run.task.input.ref)));
  const body=el("div","pane-body");
  const tab=run.browser;
  const progress=tab?.phase==="active"?
    "Chrome 已连接 · 已完成 "+tab.completed+" / "+tab.count+" 步。"+(tab.in_flight?"等待当前步骤的回执。":"请在侧栏确认下一步。"):
    tab?.phase==="issued"?"配对码已生成，等待你在目标页面点击 Kea 并确认授权。":
    tab?.phase==="expired"?"配对码已过期。重新生成后，旧码将无法使用。":"";
  const explanation=progress || next.answer || reasons[next.reason] || (paused?"已暂停新派发，已领取的步骤可以完成。":"等待下一条已核验的回执。");
  body.append(el("div","outcome "+next.status,el("p","",explanation),next.reason?el("small","mono",next.reason):null));
  if (run.source_changed) body.append(el("p","warning","当前数据源与历史快照不同。"));
  if (next.reason==="browser_required" && !paused && tab?.phase!=="active")
    body.append(button(tab?"重新生成配对码":"连接 Chrome","plus",()=>pairDialog(run),"primary"));
  if (next.status==="approval") body.append(el("p","muted","请由独立审批人在审批中心核对本地工单。"));
  if (next.status==="waiting" && !paused && run.task.input.skill==="reconcile")
    body.append(button("补充参数","plus",()=>amend(run)));
  if (run.process) body.append(el("div","process",field("执行器",run.process.provider),
    field("进程",processNames[run.process.state]||run.process.state),field("工作区",workspaceNames[run.process.workspace]||run.process.workspace)));
  const labels=node?["执行轨迹","证据","上游消息","用量"]:["执行轨迹","证据","用量"];
  if (!labels.includes(detail)) detail=labels[0];
  const tabs=el("div","subtabs",labels.map(text=>button(text,null,()=>{
    detail=text;
    stamp=null;
    $(".pane-body").scrollTop=0;
    showDetail();
  },detail===text?"sub current":"sub")));
  body.append(tabs);
  switch (detail) {
    case "执行轨迹":{
      if (next.status==="ready") {
        const live=el("p","mono muted","等待下一步 · 事件 "+trace.event_count);
        live.id="live-event";
        body.append(live);
      }
      if (!trace.spans.length) body.append(el("p","muted","尚无工具调用。"));
      for (const span of trace.spans) {
        const completed=span.state==="committed";
        const tool=span.events.find(e=>e.kind==="tool.started")?.tool;
        const ms=span.ended_ms==null?"":Math.max(0,span.ended_ms-span.started_ms)+" ms";
        const entry=el("details","step",el("summary","",el("span","step-icon "+(completed?"ok":""),icon(completed?"check":"time")),
          el("div","",el("strong","mono",tool||"等待工具"),el("small","","步骤 "+span.step+" · 尝试 "+span.span_id+" · "+span.state)),
          el("small","",ms),icon("down")),code(span.events));
        body.append(entry);
      }
      body.append(el("p","checksum","轨迹 SHA-256",el("span","mono",trace.event_checksum)));
      break;
    }
    case "证据":
      if (run.task.input.skill==="browser" && run.task.steps.length) {
        const observations=JSON.parse(run.task.steps[0].fact.values.observations);
        body.append(el("h3","","Chrome 观测"),browserSummary(observations),code(observations));
      } else {
        body.append(el("h3","","业务输入"),code(run.task.input));
        for (const s of run.task.steps) body.append(el("h3","mono",s.fact.tool),code(s.fact));
      }
      if (run.action) body.append(el("h3","","审批回执"),code(run.action));
      break;
    case "上游消息":
      if (!node.needs.length) body.append(el("p","muted","独立节点，无上游依赖。"));
      for (const name of node.needs) {
        const message=node.inbox.find(x=>x.from===name);
        body.append(el("h3","mono",name),message?code(message):el("p","muted","等待上游结束。"));
      }
      break;
    case "用量": body.append(usagePanel(trace.usage,run.reserved_units));break;
  }
  return el("section","box details",head,body);
}

function usagePanel(m,units) {
  return el("div","usage-grid",field("预留单元",units),field("预估费用",money(m)),
    field("输入 Token",m.input_tokens),field("输出 Token",m.output_tokens),
    field("业务提示词",m.prompt_bytes?m.prompt_bytes+" B":"—"),
    field("请求体（含重试）",m.request_bytes?m.request_bytes+" B":"—"),
    field("模型尝试",m.model_attempts),field("规则回退",m.rule_fallbacks),
    field("未标价调用",m.unpriced_attempts),field("未结算规划",m.unsettled_plans),
    field("外部派发（未计价）",m.unpriced_delegations||0));
}
function metrics(m) {
  return el("section","overview",el("h1","","用量统计"),el("p","muted","按最近 50 条任务记录取样，仅统计当前可见任务。工作流按子任务计算。"),
    el("div","stats short",field("样本",m.sample),field("已结束",m.terminal),field("完成耗时 P95",m.terminal?m.terminal_p95_ms+" ms":"—")),
    el("div","workspace",el("section","box info",el("h2","","调用与费用"),
      usagePanel(m.usage,m.reserved_units),el("p","muted","预留单元用于限制任务预算。费用仅覆盖已知价格的调用。")),
    el("section","box info",el("h2","","任务状态"),
      Object.entries(m.statuses).map(([s,n])=>el("div","item",badge(s),String(n))),
      el("h3","","结果码"),Object.entries(m.reasons).map(([k,n])=>el("div","item",el("span","mono",k),String(n))))));
}
function offers(items) {
  if (!items.length) return empty("暂无待审批提案","这里只显示授权范围内、由其他人发起且仍可处理的申请。",null,"approval");
  return el("section","offers",el("h1","","需要你确认的提案"),
    items.map(p=>el("article","box info",el("div","title",el("h2","","创建本地排查工单"),badge("approval")),
      el("p","",p.summary),el("div","offer-meta",field("业务对象",p.ref),field("时间窗口",p.window),field("有效期至",when(p.expires_ms))),
      el("p","checksum","提案摘要",el("span","mono",p.digest)),copyID(p.run_id),
      el("div","actions",button("拒绝",null,()=>vote(p,"reject")),button("确认建单","check",()=>vote(p,"approve"),"primary")))));
}
let pairTimer;
dialog.addEventListener("close",()=>{
  if (dialog.open) return;
  clearTimeout(pairTimer);
  // Discard any expired or dismissed one-time code from the document.
  dialog.replaceChildren();
});
function modal(title,...items) {
  clearTimeout(pairTimer);
  const heading=el("h2","",title);
  heading.id="modal-title";
  const error=el("div","form-error");
  error.setAttribute("role","alert");
  dialog.replaceChildren(el("div","box-title",heading,action("关闭","close",()=>dialog.close())),
    el("div","form",items,error));
  dialog.showModal();
}
function submitButton(label,operation,cls="primary") {
  const b=button(label,null,async()=>{
    b.disabled=true;
    const current=auth;
    try {
      await operation();
      if (auth===current && dialog.contains(b)) dialog.close();
    } catch(err) {
      if (auth===current && dialog.contains(b)) $(".form-error").textContent=err.form || describe(err);
    } finally {b.disabled=false;}
  },cls);
  return b;
}
function vote(p,decision) {
  const yes=decision==="approve";
  modal(yes?"确认创建本地工单":"拒绝这份提案",el("p","",p.summary),el("p","muted",p.ref+" · "+p.window),
    el("p","checksum","本次确认绑定",el("span","mono",p.digest)),
    submitButton(yes?"创建本地工单":"确认拒绝",async()=>{
      const result=await post("approvals/"+p.run_id,{version:p.version,digest:p.digest,decision});
      notice(yes?"本地工单已创建 · "+result.ticket_id.slice(0,8):"已拒绝提案");
      await refresh(true);
    },yes?"primary":"danger"));
}
async function download(id) {
  const current=auth;
  try {
    const response=await request("workflows/"+id+"/artifact",{as:"response"});
    const raw=await response.arrayBuffer();
    const digest=Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",raw)),x=>x.toString(16).padStart(2,"0")).join("");
    if (current!==auth) return;
    if (response.headers.get("ETag")!=='"'+digest+'"') {notice("报告校验失败，已取消下载。");return;}
    const link=el("a","");
    link.href=URL.createObjectURL(new Blob([raw],{type:"application/json"}));
    link.download="kea-"+id+".json";
    link.click();
    setTimeout(()=>URL.revokeObjectURL(link.href),3000);
  } catch(err) {if (auth===current) notice(describe(err));}
}
function commands(item,group,status) {
  const id=opened, prefix=(group?"workflows/":"runs/")+id+"/";
  if (terminal(status)) return group?button("下载报告","download",()=>download(id)):null;
  const act=async cmd=>{
    await post(prefix+cmd,group?{revision:item.revision}:{version:item.version});
    await refresh(true);
  };
  const actions=el("div","actions");
  if (group) {
    const resume=status==="paused", cmd=resume?"resume":"pause";
    actions.append(button(resume?"继续":"暂停",cmd,async event=>{
      event.currentTarget.disabled=true;
      try {await act(cmd);}
      catch(err) {notice(describe(err));refresh(true);}
    }));
  }
  actions.append(button("取消","stop",()=>modal(group?"取消工作流":"取消任务",
    el("p","","取消尚未结束的执行，保留已有证据。已经创建的工单不会被撤回。"),
    submitButton("确认取消",()=>act("cancel"),"danger")),"btn quiet-danger"));
  return actions;
}
function amend(run) {
  const window=el("input",""),amount=el("input","");
  window.type="date"; window.value=run.task.input.window||""; window.disabled=Boolean(window.value);
  amount.type="number"; amount.min="0"; amount.value=run.task.input.reported??"";
  amount.disabled=amount.value!=="";
  modal("补充对账参数",el("label","","UTC 日期",window),el("label","","页面金额（美分）",amount),
    submitButton("提交参数",async()=>{
      if (!window.value || amount.value==="" || amount.valueAsNumber<0 || !Number.isSafeInteger(amount.valueAsNumber))
        throw {form:"请填写有效日期和非负整数金额。"};
      await post("runs/"+run.task.id+"/input",{version:run.version,window:window.value,reported:amount.valueAsNumber});
      await refresh(true);
    }));
}

const exampleWindow="2026-06-01T12:00:00Z";
function templates() {
  const perp=ref=>({tasks:["quality","latency","reconcile","position","trader","risk"].map((name,i)=>({
    name,needs:i<2?[]:[i===2?"quality":"reconcile"],input:{skill:"perp_"+name,ref,window:exampleWindow}
  }))});
  return [
    {key:"settled",title:"完整数据核验",note:"核对水位、账本、仓位、收益、风险与延迟。",icon:"database",body:perp("settled")},
    {key:"case-42",title:"缺失分录排查",note:"账本缺少分录，独立检查链路延迟。",icon:"search",body:perp("case-42")},
    {key:"gap",title:"水位缺口排查",note:"数据不完整时，拦截下游财务结论。",icon:"pulse",body:perp("gap")},
    {key:"incident",title:"故障排查与审批",note:"人工确认本地工单后，再查询排查手册。",icon:"approval",
      body:{tasks:[
        {name:"incident",input:{skill:"incident",ref:"checkout",window:exampleWindow}},
        {name:"reference",needs:["incident"],input:{skill:"knowledge",ref:"runbooks",question:"Redis 复制延迟"}}
      ]}},
    {key:"orders",title:"并行金额对账",note:"分别核对两笔订单，比较页面、接口和底账。",icon:"layers",
      body:{tasks:[42,43].map(n=>({name:"order"+n,input:{skill:"reconcile",ref:"order-"+n,reported:400,window:"2026-06-01"}}))}},
  ];
}
const grantFor = input => auth.session.read.find(g=>g.skill===input?.skill && g.ref===input?.ref);
const allowed = body => body.tasks.every(t=>grantFor(t.input)?.data_mode==="example");

// The editor submits the original text. Only the server can decide whether
// duplicate members, scope, task names, dependencies and inputs are valid.
function createDialog(event,initial) {
  const group=page==="flow";
  const options=el("select",""), help=el("p","muted"), area=el("textarea",""),warning=el("p","warning");
  area.spellcheck=false;
  area.setAttribute("aria-label","请求 JSON");
  const choices=group ? templates().filter(t=>allowed(t.body)) :
    auth.session.read.map((g,i)=>{
      const input={skill:g.skill,ref:g.ref};
      if (g.skill==="reconcile") Object.assign(input,{window:"2026-06-01",reported:400});
      if (g.skill==="analytics") input.window="2026-06-01";
      if (g.skill.startsWith("perp_") || g.skill==="incident") input.window=exampleWindow;
      if (g.skill==="knowledge") input.question="Redis 复制延迟";
      return {key:String(i),title:nameOf(g.skill)+" · "+g.ref+" · "+modeOf(g.data_mode),
        note:"提交前请核对业务对象、日期和输入值。",body:input};
    });
  const first=auth.session.read[0];
  const draft={skill:first.skill,ref:first.ref};
  choices.push({key:"custom",title:"自定义 JSON",note:"每个节点使用独立名称。needs 只能引用同一工作流里的名称。",
    body:group?{tasks:[{name:"check",input:draft}]}:draft});
  for (const opt of choices) {
    const item=el("option","",opt.title);
    item.value=opt.key;
    options.append(item);
  }
  const inspect=()=>{
    let inputs;
    try {
      const value=JSON.parse(area.value);
      inputs=group?value.tasks.map(t=>t.input):[value];
    } catch {
      warning.textContent="请检查 JSON 结构。";
      return;
    }
    const modes=inputs.map(input=>grantFor(input)?.data_mode);
    const notes=[];
    if (modes.some(x=>!x)) notes.push("含未授权或未绑定的数据源。");
    if (modes.includes("browser")) notes.push("需要在指定的 Chrome 标签页中单独授权。");
    if (modes.includes("external")) notes.push("外部执行会向配置的供应商发送批准的源码，可能产生费用。");
    if (modes.includes("live")) notes.push("将访问配置的实时数据源。");
    if (modes.includes("export")) notes.push("将读取已绑定的业务快照。");
    if (auth.session.planner_configured) notes.push("此服务已配置模型，规划调用可能产生费用。");
    warning.textContent=notes.join(" ");
  };
  const fill=()=>{
    const choice=choices.find(t=>t.key===options.value);
    area.value=JSON.stringify(choice.body,null,2);
    help.textContent=choice.note;
    inspect();
  };
  options.onchange=fill;
  area.oninput=inspect;
  if (choices.some(t=>t.key===initial)) options.value=initial;
  fill();
  let key,previous;
  const submit=submitButton(group?"提交工作流":"提交任务",async()=>{
    const raw=area.value;
    if (raw!==previous) {key=crypto.randomUUID();previous=raw;}
    const result=await post(group?"workflows":"runs",raw,key);
    navigate(group?"flow":"tasks",group?result.id:result.task.id);
  });
  modal(group?"新建工作流":"新建任务",el("label","",group?"工作流模板":"技能与对象",options),
    help,area,warning,submit);
}


function browserSummary(observations) {
  const m=observations[0]?.metrics;
  const box=el("div","info");
  if (m?.width) box.append(field("可用视口",m.width+" × "+m.height),
    field("首字节",m.ttfb_ms?m.ttfb_ms+" ms":"未观测到"),field("可见请求",m.requests+" 个"),
    field("状态不可见",m.opaque+" 个"),field("4xx / 5xx",m.http_4xx+" / "+m.http_5xx),
    field("最慢请求",m.slowest_ms?m.slowest_ms+" ms":"未观测到"));
  if (m?.resources>=250) box.append(el("p","warning","资源历史可能受缓冲区限制，建议结合实时采样判断。"));
  for (const {op,code,metrics:v} of observations.slice(1)) {
    if (code!=="ok") box.append(field(op,code));
    else if (op==="sample") box.append(field("DOM 变化",v.updates+" 次 / "+v.elapsed_ms+" ms"),field("长任务",v.long_tasks+" 个"),
      field("采样请求",v.requests+" 个"),field("采样状态不可见",v.opaque+" 个"),
      field("采样 4xx / 5xx",v.http_4xx+" / "+v.http_5xx));
    else if (op==="focus") box.append(field("目标尺寸",v.width+" × "+v.height),field("中心遮挡",v.covered?"有":"无"));
    else if (op==="count") box.append(field("可见 / 匹配",v.visible+" / "+v.matches));
    else if (op==="click") box.append(field("确认点击","已派发"));
  }
  box.append(el("p","muted","浏览器可见范围内的观测。DOM 更新不能证明业务数据新鲜，跨域状态不可见时需另查服务日志。"));
  return box;
}

function option(value,title) {
  const item=el("option","",title);
  item.value=value;
  return item;
}

// Only offer exact grants from the current session. An existing run cannot
// be switched to another site. Starting an investigation never authorizes it.
function pairDialog(run) {
  const sites=el("select","");
  const grants=auth.session.read.filter(g=>g.skill==="browser" && (!run || g.ref===run.task.input.ref));
  for (const {ref} of grants) sites.append(option(ref,ref==="local-tab"?"本机演练页":"https://"+ref));
  if (!sites.length) {notice("当前账号没有可用的浏览器站点。");return;}
  sites.disabled=Boolean(run);
  const preset=el("select","");
  const plan=el("textarea","");
  plan.spellcheck=false;
  plan.setAttribute("aria-label","排查步骤");
  const editor=el("details","",el("summary","","查看或编辑步骤 JSON"),plan);
  const fill=()=>{
    const steps=[{op:"inspect"}];
    switch(preset.value) {
      case "lab": steps.push({op:"click",target:"button",label:"显示延迟"},{op:"focus",target:"#latency"});break;
      case "updates": steps.push({op:"sample",target:"body"});break;
      case "rows": steps.push({op:"count",target:"[role=row]"},{op:"sample",target:"[role=row]"});break;
      case "locate": steps.push({op:"focus",target:"main"});break;
    }
    plan.value=JSON.stringify(steps,null,2);
    editor.open=preset.value==="locate";
  };
  sites.onchange=()=>{
    preset.replaceChildren();
    if (sites.value==="local-tab") preset.append(option("lab","演练点击并定位延迟明细"));
    preset.append(option("updates","页面性能与 2 秒更新采样"),option("inspect","只查看页面概况"),
      option("rows","统计并观察表格行 [role=row]"),option("locate","定位指定元素 · 可修改选择器"));
    fill();
  };
  preset.onchange=fill;
  sites.onchange();
  let key,previous;
  const generate=button("生成配对码","lock",async()=>{
    generate.disabled=true;
    const site=sites.value;
    const locked=sites.disabled;
    sites.disabled=true;
    try {
      const steps=JSON.parse(plan.value);
      if (!Array.isArray(steps) || steps[0]?.op!=="inspect" || steps.length>6) throw new SyntaxError();
      if (!run) {
        if (previous!==site) {key=crypto.randomUUID();previous=site;}
        run=await post("runs",{skill:"browser",ref:site},key);
        if (!dialog.open || !dialog.contains(generate)) return;
        navigate("tasks",run.task.id);
      }
      const link=await post("runs/"+run.task.id+"/browser",{version:run.version,plan:steps});
      if (!dialog.open || !dialog.contains(generate)) return;
      showPair(run,link);
      refresh(true);
    } catch(err) {
      if (dialog.contains(generate)) {
        editor.open=true;
        $(".form-error").textContent=err instanceof SyntaxError || err.status===400?
          "请检查步骤。第一步必须为 inspect，最多 6 步，仅支持简单选择器与受限点击。":describe(err);
      }
    } finally {generate.disabled=false;sites.disabled=locked || Boolean(run);}
  },"primary");
  modal("连接 Chrome",el("label","","目标页面",sites),el("label","","排查方案",preset),
    el("p","muted","每一步都要在 Chrome 侧栏确认。切换标签、跳转或关闭侧栏会停止。"),editor,generate);
}

// The extension receives one short-lived job code after a trusted click.
// Never hand the account's bearer token to the extension or put it in a URL.
function showPair(run,link) {
  const site=link.site, code=location.port+"."+link.secret;
  const connect=el("button","primary","打开排查窗口");
  connect.type="button";
  connect.id="kea-open-tab";
  connect.dataset.site=site;
  connect.dataset.code=link.secret;
  connect.dataset.deadline=String(link.deadline_ms);
  const installed=document.documentElement.dataset.keaExtension==="ready" && location.hostname==="127.0.0.1";
  const copy=button("复制配对码","copy",async()=>{
    try {await navigator.clipboard.writeText(code);copy.textContent="已复制";}
    catch {value.type="text";value.select();copy.textContent="请手动复制";}
  });
  const value=el("input","mono");
  value.type="password";
  value.readOnly=true;
  value.autocomplete="off";
  value.value=code;
  value.setAttribute("aria-label","一次性配对码");
  const status=el("p","muted","有效期至 "+when(link.deadline_ms)+"，只用于这次任务。请勿分享。");
  const renew=button("重新配对","refresh",()=>pairDialog(run));
  modal("授权一个标签页",el("h3","",site==="local-tab"?"本机演练页":"https://"+site),
    el("p","",installed?"打开独立窗口后，找到绿色的 Kea 排查标签。点击拼图里的 Kea，或按 ⌥⇧K（Alt+Shift+K），再在侧栏授权。":
      "请在 Chrome 加载 Kea 扩展后刷新控制台。也可在已有页面点击扩展图标并粘贴配对码。"),
    installed?connect:null,el("label","","在已有标签页配对",value),el("div","actions",copy,renew),status);
  pairTimer=setTimeout(()=>{
    if (!dialog.contains(value)) return;
    status.textContent="配对码已过期。如已连接，请在侧栏继续。尚未连接可点重新配对。";
    connect.disabled=copy.disabled=true;
    delete connect.dataset.code;
    value.value="";
  },Math.max(0,link.deadline_ms-Date.now()));
}
