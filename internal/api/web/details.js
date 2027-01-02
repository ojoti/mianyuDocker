import { $, badge, copy, cores, empty, envPath, esc, icon, memory, option, pair, phaseNames, problem, request, time, tool, verb } from "./core.js";
import { openDialog } from "./forms.js";
import { actions, retryable } from "./views.js";
import { toolButtons } from "./tools.js";
import { fleetButtons } from "./fleet.js";

function endpoint(port) {
  const address = port.url || (port.hostPort ? `${port.host}:${port.hostPort}` : "");
  const link = /^https?:\/\//i.test(address) ?
    `<a class="tool" href="${esc(address)}" title="打开访问地址" aria-label="打开访问地址" target="_blank" rel="noopener noreferrer">${icon("arrow-up-right")}</a>` : "";
  return pair(`${esc(port.name)} / ${esc(port.protocol)}`,address ? `<div class="tools">${copy(address)}${link}</div>` : "未发布");
}

function overview(env) {
  const {spec,status} = env, r = spec.resources.limits;
  const stable=["RUNNING","STOPPED"].includes(status.phase);
  return `<div class="tools env-extra">${fleetButtons(env)}${toolButtons(env)}
    ${stable&&!env.orderId?tool("ws-clone","copy","克隆或迁移",env.id):""}
    ${stable&&spec.ports?.some(p=>p.exposure==="PUBLIC"&&p.protocol==="TCP")?tool("ws-route","network","域名绑定",env.id):""}
    ${stable?tool("ports","network","端口管理",env.id)+tool("reinstall","rotate-ccw","重装环境",env.id,"danger-text"):""}</div>
    <dl>${pair("环境 ID",copy(env.id))}${pair("状态",badge(status.phase))}
    ${status.reason ? pair("原因",esc(problem({code:status.reason,message:status.reason}))) : ""}
    ${pair("模板",`${esc(spec.templateId)} · v${spec.templateVersion}`)}
    ${pair("容器镜像",copy(spec.resolvedImage))}${pair("节点",esc(status.nodeId) || "未分配")}
    ${pair("CPU / 内存",`${cores(r.cpuMilli)} / ${memory(r.memoryMiB)}`)}
    ${pair("临时磁盘",r.ephemeralDiskGiB ? `${r.ephemeralDiskGiB} GiB` : "只读根文件系统")}
    ${pair("持久卷",(esc(spec.volumePath)||"无")+(spec.volumeGiB?` · ${spec.volumeGiB} GiB`:""))}
    ${spec.uploadMbps||spec.downloadMbps?pair("上行 / 下行",`${spec.uploadMbps||"不限"} / ${spec.downloadMbps||"不限"} Mbps`):""}
    ${pair("进程上限",r.pids)}${pair("配置版本",`v${env.revision}`)}
    ${pair("创建时间",time(env.createdAt))}${pair("到期时间",time(status.expiresAt))}
    ${(status.endpoints || []).map(endpoint).join("")}
    ${env.clientReferenceId ? pair("业务编号",copy(env.clientReferenceId)) : ""}
    ${env.description ? pair("描述",esc(env.description)) : ""}</dl>`;
}

async function loadEvents(el,id,cursor="") {
  const response = await request(`${envPath(id)}/events?limit=30&cursor=${encodeURIComponent(cursor)}`);
  if (!el.isConnected) return;
  if (!cursor) el.innerHTML = '<ol class="events"></ol>';
  $(".older",el)?.remove();
  const list = $("ol",el);
  list.insertAdjacentHTML("beforeend",response.items.map(e=>`<li><time>${time(e.occurredAt)}</time>
    <div>${e.previousPhase?esc(phaseNames[e.previousPhase] || e.previousPhase)+" → ":""}${badge(e.currentPhase)}</div>
    ${e.reason?`<small>${esc(e.reason)}</small>`:""}</li>`).join(""));
  if (!list.children.length) el.innerHTML = empty("暂无事件");
  if (response.nextCursor) {
    el.insertAdjacentHTML("beforeend",'<button class="older">更早事件</button>');
    const button = $(".older",el);
    button.onclick = async ()=>{
      button.disabled=true;
      try {await loadEvents(el,id,response.nextCursor)}
      catch (e) {button.disabled=false;button.textContent=e.message+"，重新加载"}
    };
  }
}

async function loadLogs(el,id) {
  el.innerHTML = `<div class="log-tools"><select aria-label="日志行数">${[100,200,500,1000].map(n=>option(n,`最近 ${n} 行`,n===200)).join("")}</select>
    <div class="spacer"></div>${tool("copy-logs","copy","复制日志")}${tool("refresh-logs","refresh-cw","刷新日志")}</div>
    <pre tabindex="0"></pre>`;
  const refresh = $('[data-action="refresh-logs"]',el), select = $("select",el), pre = $("pre",el);
  const load = async ()=>{
    refresh.disabled = select.disabled = true;
    pre.textContent = "正在读取日志...";
    try {
      const data = await request(`${envPath(id)}/logs?limit=${select.value}`);
      pre.textContent = data.items?.join("\n") || "暂无日志";
      pre.scrollTop = pre.scrollHeight;
    } catch (e) {pre.textContent=e.message}
    finally {refresh.disabled=select.disabled=false}
  };
  refresh.onclick = select.onchange = load;
  await load();
}

export async function showEnvironment(id,tab="detail") {
  const env = await showLoading(envPath(id),"环境详情");
  if (!env) return;
  const tabs = [["detail","概览"],["events","事件"]];
  if (env.status.nodeId && ["RUNNING","STOPPED","FAILED"].includes(env.status.phase)) tabs.push(["logs","日志"]);
  if (!tabs.some(([key])=>key===tab)) tab = "detail";
  openDialog(env.name,`<div class="tabs">${tabs.map(([key,name])=>
    `<button data-action="${key}" data-value="${esc(id)}" aria-pressed="${tab===key}">${name}</button>`).join("")}
    <div class="spacer"></div>${tool(tab,"refresh-cw","刷新详情",id)}</div><div id="panel">加载中...</div>`,
    `${actions(env)}<div class="spacer"></div><button data-action="close">关闭</button>`);
  const el = $("#panel");
  try {
    if (tab==="detail") el.innerHTML = overview(env);
    if (tab==="events") await loadEvents(el,id);
    if (tab==="logs") await loadLogs(el,id);
  } catch (e) {el.textContent=e.message}
}

export async function showLoading(path,title) {
  openDialog(title,'<p class="loading">加载中...</p>');
  const el = $(".loading",$("#dialog"));
  try {
    const data = await request(path);
    return el.isConnected && $("#dialog").open ? data : null;
  } catch (e) {
    el.textContent=e.message;
    return null;
  }
}

export async function showOperation(id) {
  const op = await showLoading(`/operations/${encodeURIComponent(id)}`,"任务详情");
  if (!op) return;
  openDialog(`${verb(op.type)}环境`, `<dl>${pair("任务 ID",copy(op.id))}
    ${pair("环境名称",`<button class="link" data-action="detail" data-value="${esc(op.resourceId)}">${esc(op.environmentName)}</button>`)}
    ${pair("目标版本",`v${op.targetRevision}`)}${pair("状态",badge(op.status,true))}${pair("进度",`${op.progress}%`)}
    ${pair("提交时间",time(op.createdAt))}${pair("开始时间",time(op.startedAt))}${pair("结束时间",time(op.finishedAt))}
    ${op.retriedOperationId?pair("原任务",copy(op.retriedOperationId)):""}
    ${op.error?pair("错误码",copy(op.error.code))+pair("失败原因",esc(problem(op.error))):""}</dl>`,
    `${tool("operation","refresh-cw","刷新任务",id)}<div class="spacer"></div>
    ${retryable(op)?`<button class="primary" data-action="retry" data-value="${esc(id)}">${icon("rotate-ccw")}重试</button>`:""}
    <button data-action="close">关闭</button>`);
}
