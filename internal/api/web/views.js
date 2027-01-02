import { $, badge, copy, cores, empty, esc, icon, memory, option, pages, pair, phaseNames, state, time, tool, verb } from "./core.js";

const resourceRows = [
  ["environments", "环境预占", "boxes", n => `${n} 个`],
  ["cpuMilli", "CPU 预占", "cpu", cores],
  ["memoryMiB", "内存预占", "memory-stick", memory],
  ["ephemeralDiskGiB", "磁盘预占", "hard-drive", n => `${n} GiB`]
];

export function meters(capacity, reserved) {
  return `<div class="meters">${resourceRows.filter(([key]) => key in capacity).map(([key, title, glyph, format]) => {
    const used = reserved[key], total = capacity[key];
    const unavailable = key==="ephemeralDiskGiB" && !state.overview.nodes.some(n=>n.diskQuota || n.volumeQuota);
    const ratio = total ? Math.round(used / total * 100) : 0;
    return `<div class="meter ${key}">
      <div>${icon(glyph)}${title}<small>${total && !unavailable ? ratio + "%" : "未启用"}</small></div>
      <p><strong>${format(used)}</strong> / ${format(total)}</p>
      <progress aria-label="${title}" value="${Math.min(ratio,100)}" max="100"></progress></div>`;
  }).join("")}</div>`;
}

export function actions(env) {
  const id = env.id, phase = env.status.phase;
  let result = "";
  if (phase === "STOPPED") result += tool("start","play","启动",id);
  if (phase === "RUNNING") result += tool("stop","square","停止",id) + tool("restart","rotate-cw","重启",id);
  if (env.orderId) result += tool("biz-related","file-text","关联订单",env.orderId);
  else if (["RUNNING","STOPPED"].includes(phase)) result += tool("edit","sliders-horizontal","改配",id);
  if (env.status.nodeId && ["RUNNING","STOPPED","FAILED"].includes(phase)) result += tool("logs","square-terminal","日志",id);
  if (!["DELETING","EXPIRING","DELETED"].includes(phase)) result += tool("delete","trash-2","删除",id,"danger-text");
  return `<div class="tools">${result}</div>`;
}

function pager(page, more, label, prefix) {
  const arrow = (dir, disabled, title, glyph) => `<button class="tool bordered" title="${title}" aria-label="${title}"
    data-action="${prefix}-${dir}" ${disabled ? "disabled" : ""}>${icon(glyph)}</button>`;
  return `<div class="pager">${label}<div class="spacer"></div>${arrow("prev",page===1,"上一页","chevron-left")}
    第 ${page} 页 ${arrow("next",!more,"下一页","chevron-right")}</div>`;
}

export function table(headers, rows) {
  return `<table><thead><tr>${headers.map(title=>`<th>${title}</th>`).join("")}</tr></thead>
    <tbody>${rows.map(row=>`<tr>${row.map((v,i)=>`<td data-label="${headers[i]}">${v}</td>`).join("")}</tr>`).join("")}</tbody></table>`;
}

export function environmentRows() {
  const q = state.query.trim().toLowerCase();
  const rows = state.envs.map(e => {
    const limits = e.spec.resources.limits;
    return [
      `<div class="env-select"><input type="checkbox" aria-label="选择 ${esc(e.name)}" value="${esc(e.id)}" ${state.selected.has(e.id)?"checked":""}>
        <button class="link env-name" data-action="detail" data-value="${esc(e.id)}">${icon("box")}${esc(e.name)}</button></div>
        <small>${esc(e.spec.templateId)} · v${e.spec.templateVersion}</small>`,
      badge(e.status.phase),
      `${cores(limits.cpuMilli)} / ${memory(limits.memoryMiB)}`,
      `<time>${time(e.status.expiresAt)}</time>`,
      actions(e)
    ];
  });
  if (!rows.length) return (q || state.phase) ?
    empty("没有匹配的环境",`<button data-action="clear">清空筛选</button>`) : empty("当前项目暂无环境");
  return table(["环境名称","状态","CPU / 内存","到期时间","操作"], rows) +
    pager(state.envCursors.length,!!state.envNext,`本页 ${rows.length} 个环境`,"env");
}

function environments() {
  const phases = ["RUNNING","STOPPED","FAILED","PENDING","SCHEDULING","PULLING_IMAGE","PROVISIONING","STOPPING","UPDATING","EXPIRING","DELETING"];
  return meters(state.overview.quota,state.overview.reserved) +
    `<section><div class="toolbar env-bar">
      <label class="field search">${icon("search")}<input type="search" id="query" maxlength="128" placeholder="搜索环境" title="名称、ID、模板或业务编号" aria-label="搜索环境" value="${esc(state.query)}"></label>
      <select id="phase" aria-label="环境状态"><option value="">全部状态</option>${phases.map(v=>option(v,phaseNames[v],v===state.phase)).join("")}</select>
      <select id="sort" aria-label="排序">${[["latest","最新创建"],["oldest","最早创建"],["expiry","即将到期"]].map(([v,n])=>option(v,n,v===state.sort)).join("")}</select>
      <div class="spacer"></div><button data-action="ws-bulk">${icon("boxes")}批量操作<span id="selection-count">${state.selected.size||""}</span></button>
    </div><div id="rows">${environmentRows()}</div></section>`;
}

export function retryable(op) {
  const env = state.envs.find(e=>e.id===op.resourceId);
  return op.status === "FAILED" && op.error?.retryable && env?.status.phase === "FAILED" &&
    env.revision === op.targetRevision;
}

function operations() {
  const statuses = ["QUEUED","RUNNING","SUCCEEDED","FAILED","CANCELED"];
  const rows = state.ops.map(op=>[
    `<button class="link" data-action="operation" data-value="${esc(op.id)}">${verb(op.type)}环境</button>
      <small title="${esc(op.id)}">${esc(op.id.slice(0,14))}...</small>`,
    `<button class="link" data-action="detail" data-value="${esc(op.resourceId)}">${esc(op.environmentName)}</button>`,
    badge(op.status,true),
    `${op.progress}%`,
    `<time>${time(op.createdAt)}</time>`,
    `<div class="tools">${tool("operation","file-text","任务详情",op.id)}${retryable(op)?tool("retry","rotate-ccw","重试",op.id):""}</div>`
  ]);
  return `<section><div class="toolbar"><select id="op-status" aria-label="操作状态"><option value="">全部状态</option>
    ${statuses.map(v=>option(v,v==="RUNNING"?"执行中":phaseNames[v],v===state.opStatus)).join("")}</select></div>
    ${rows.length ? table(["操作","环境名称","状态","进度","提交时间","详情"],rows) : empty("没有匹配的操作记录")}
    ${pager(state.cursors.length,!!state.next,`本页 ${rows.length} 条记录`,"op")}</section>`;
}

function apiInfo() {
  const base = location.origin, project = state.overview.projectId;
  return `<section class="info"><h2>${icon("code-xml")}服务地址<div class="spacer"></div>
    <a class="button" href="/openapi.yaml" download>${icon("download")}OpenAPI</a></h2>
    <dl>${pair("API 地址",copy(`${base}/api/v1`))}${pair("授权端点",copy(`${base}/oauth2/token`))}
    ${pair("授权方式","OAuth 2.0 · Client Credentials")}${pair("项目 ID",copy(project))}
    ${pair("创建环境",copy(`${base}/api/v1/projects/${encodeURIComponent(project)}/environments`))}
    ${pair("Webhook ID",state.overview.webhookId ? copy(state.overview.webhookId) : "未配置")}</dl></section>`;
}

const views = {environments,operations,api:apiInfo};
const groups = {environments:"资源",products:"业务",alerts:"运维与对接"};
export function render() {
  const {view,overview} = state;
  $("#title").textContent = $("#crumb").textContent = pages[view][0];
  $("#project").textContent = overview.projectId;
  $("#brand-name").textContent = overview.displayName || "mianyuDocker";
  $("#node-link").innerHTML = badge(overview.node.status);
  $("#add").hidden = view !== "environments";
  $("#add").disabled = overview.node.status !== "READY" || !state.templates.length;
  const notice = $("#notice");
  notice.hidden = !["environments","templates"].includes(view) || overview.node.status === "READY" && state.templates.length>0;
  notice.textContent = overview.node.status !== "READY" ? "节点暂不可用，创建已暂停。请检查 Node Agent 和 Docker 服务。" : "项目没有可用的环境模板。";
  $("nav").innerHTML = Object.entries(pages).map(([id,[name,glyph]]) =>
    `${groups[id]?`<small>${groups[id]}</small>`:""}<a href="#${id}" ${id===view?'aria-current="page"':""}>${icon(glyph)}${name}</a>`).join("");
  const searching = document.activeElement === $("#query");
  const cursor = searching ? $("#query").selectionStart : 0;
  $("#content").innerHTML = views[view]?.() ?? '<p class="loading">正在加载...</p>';
  if (searching && $("#query")) {
    $("#query").focus({preventScroll:true});
    $("#query").setSelectionRange(cursor,cursor);
  }
}
