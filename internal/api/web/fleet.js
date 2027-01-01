import { $, badge, copy, cores, envPath, esc, icon, memory, pair, request, state, time, toast, tool } from "./core.js";
import { openDialog } from "./forms.js";
import { meters } from "./views.js";

const warnings = {
  NODE_OFFLINE:"节点离线", CONTAINER_MISSING:"容器缺失", CONTAINER_EXITED:"容器意外停止",
  UNEXPECTED_RUNNING:"容器意外启动", CONTAINER_UNHEALTHY:"健康检查失败"
};
let nodes = [], generation = 0;

function nodeRow(n) {
  const labels = [n.region,n.group,n.line].filter(Boolean).join(" / ");
  const tools = tool("fleet-edit","settings-2","节点策略",n.id) +
    (n.local ? "" : tool("fleet-rotate","key-round",n.enabled?"轮换凭证":"重新启用",n.id)) +
    (!n.local && n.enabled ? tool("fleet-disable","server-off","禁用节点",n.id,"danger-text") : "");
  const ports = n.portStart ? `${n.portStart} - ${n.portEnd}` : "Docker 自动分配";
  return `<tr><td data-label="节点"><button class="link" data-action="fleet-info" data-value="${esc(n.id)}">${esc(n.id)}</button>
    <small>${esc(labels || (n.local?"本机节点":"远程节点"))}</small></td>
    <td data-label="状态">${badge(n.status)}</td>
    <td data-label="预占 / 容量"><span>${cores(n.reserved.cpuMilli)} / ${cores(n.allocatable.cpuMilli)}
      <small>${memory(n.reserved.memoryMiB)} / ${memory(n.allocatable.memoryMiB)}</small></span></td>
    <td data-label="端口池"><span>${ports}<small>${n.portStart?`已分配 ${n.portUsed} 个 · `:""}${n.environments} 个环境</small></span></td>
    <td data-label="最近心跳"><time>${time(n.lastHeartbeat)}</time></td>
    <td data-label="管理"><div class="tools">${tools}</div></td></tr>`;
}

export async function showFleetPage() {
  const version = ++generation;
  const result = await request("/admin/nodes");
  if (version!==generation || state.view!=="nodes") return;
  nodes=result.items;
  const ready=nodes.filter(n=>n.status==="READY").length;
  const alerts=result.alerts.map(a=>`<li><time>${time(a.occurredAt)}</time>
    <strong>${esc(warnings[a.code] || a.code)}</strong><small>${esc(a.nodeId)}</small>
    ${a.environmentId?`<button class="link" data-action="detail" data-value="${esc(a.environmentId)}">${esc(a.environmentId)}</button>`:""}</li>`).join("");
  $("#content").innerHTML=`<section class="fleet">
    <div class="toolbar"><h2>${icon("server")}节点池</h2><small>${ready} / ${nodes.length} 可调度</small>
    <div class="spacer"></div><button class="primary" data-action="fleet-add">${icon("plus")}接入节点</button></div>
    <table><thead><tr><th>节点 / 区域</th><th>状态</th><th>预占 / 容量</th><th>端口池</th><th>最近心跳</th><th>管理</th></tr></thead>
      <tbody>${nodes.map(nodeRow).join("")}</tbody></table></section>
    <h2>项目配额</h2>${meters(state.overview.quota,state.overview.reserved)}
    <section class="info"><h2>${icon("circle-alert")}运行告警</h2>
      ${alerts?`<ol class="events fleet-alerts">${alerts}</ol>`:"<small>暂无运行告警</small>"}</section>`;
}

function info(n) {
  openDialog("节点详情",`<dl>${pair("节点 ID",copy(n.id))}${pair("主机名",esc(n.name))}
    ${pair("状态",badge(n.status))}${pair("Docker 版本",esc(n.dockerVersion)||"未上报")}
    ${pair("区域",esc(n.region)||"未分配")}${pair("分组",esc(n.group)||"未分组")}${pair("线路",esc(n.line)||"未设置")}
    ${pair("物理资源",`${cores(n.physicalCpuMilli)} · ${memory(n.physicalMemoryMiB)}`)}
    ${pair("可调度容量",`${cores(n.allocatable.cpuMilli)} · ${memory(n.allocatable.memoryMiB)}`)}
    ${pair("磁盘预占",n.diskQuota?`${n.reserved.ephemeralDiskGiB || 0} / ${n.allocatable.ephemeralDiskGiB || 0} GiB`:"未启用硬配额")}
    ${pair("公网端口",state.overview.allowPublicPorts?"允许":"禁止")}${pair("异常自愈",n.autoRepair?"开启":"关闭")}
    ${pair("最近心跳",time(n.lastHeartbeat))}</dl>`,
    `<button data-action="fleet-edit" data-value="${esc(n.id)}">${icon("settings-2")}节点策略</button>`);
}

function policyFields(n) {
  const text=(name,label)=>`<label>${label}<input name="${name}" value="${esc(n?.[name])}" maxlength="128"></label>`;
  const number=(name,label,min,max)=>`<label>${label}<input name="${name}" type="number" required
    min="${min}" max="${max}" value="${n?.[name]??min}"></label>`;
  return `<div class="grid"><label>节点 ID<input name="id" required maxlength="63" value="${esc(n?.id)}"
    ${n?"readonly":'pattern="[a-z0-9][a-z0-9_\\-]{0,62}" placeholder="例如 east-1"'}></label>
    ${text("region","区域")}${text("group","分组")}${text("line","线路")}
    ${number("cpuPercent","CPU 分配率（%）",100,400)}${number("memoryPercent","内存分配率（%）",100,200)}
    ${number("portStart","端口池起点",0,65535)}${number("portEnd","端口池终点",0,65535)}
    <label class="check"><input type="checkbox" name="maintenance" ${n?.maintenance?"checked":""}>维护模式</label>
    <label class="check"><input type="checkbox" name="autoRepair" ${n?.autoRepair===false?"":"checked"}>异常自愈</label></div>
    <small class="fleet-port-hint">端口范围 1024 至 65535，双零为 Docker 自动分配。</small>`;
}

function nodeForm(action,n) {
  const adding=action==="fleet-add", rotating=action==="fleet-rotate", disabling=action==="fleet-disable";
  const title=adding?"接入节点":rotating?(n.enabled?"轮换凭证":"重新启用"):disabling?"禁用节点":"节点策略";
  const prompt=disabling?"节点将停止接收任务，现有凭证失效。": "旧凭证会立即失效，需使用新凭证重新注册节点。";
  const body=disabling || rotating ? `<p>${esc(n.id)}：${prompt}</p>` : policyFields(n);
  openDialog(title,`<form id="fleet-form">${body}<div class="form-error" role="alert"></div></form>`,
    `<button data-action="close">取消</button><button type="submit" form="fleet-form" class="${disabling?"danger":"primary"}">${
      adding?"生成凭证":rotating || disabling?title:"保存"}</button>`);
  const form=$("#fleet-form"), dialog=$("#dialog");
  form.onsubmit=async event=>{
    event.preventDefault();
    if (dialog.dataset.busy) return;
    const error=$(".form-error",form);
    error.textContent="";
    const data=new FormData(form);
    const path="/admin/nodes"+(adding?"":`/${encodeURIComponent(n.id)}`)+(rotating?"/rotate":disabling?"/disable":"");
    const options={method:action==="fleet-edit"?"PUT":"POST"};
    if (!rotating && !disabling) {
      const p=Object.fromEntries(data);
      for (const k of ["cpuPercent","memoryPercent","portStart","portEnd"]) p[k]=Number(p[k]);
      if ((p.portStart || p.portEnd) && (p.portStart<1024 || p.portEnd<p.portStart)) {
        error.textContent="端口池起点至少为 1024，终点不能小于起点。";
        return;
      }
      p.maintenance=data.has("maintenance");
      p.autoRepair=data.has("autoRepair");
      options.body=p;
    }
    dialog.dataset.busy="1";
    dialog.querySelectorAll("button,input").forEach(el=>el.disabled=true);
    try {
      const result=await request(path,options);
      if (!form.isConnected) return;
      if (result?.token) {
        openDialog("节点凭证",`<dl id="fleet-key">${pair("节点 ID",copy(result.id))}
          ${pair("一次性显示",copy(result.token))}</dl>`,
          `<button class="primary" data-action="close">完成</button>`);
        const key=$("#fleet-key");
        dialog.addEventListener("close",()=>key.remove(),{once:true});
      } else {
        dialog.close();
        toast("节点配置已更新");
      }
      showFleetPage().catch(e=>toast(e.message,true));
    } catch(e) {
      error.textContent=e.status===409?"节点已存在、仍有预占资源，或端口范围与现有租约冲突。":e.message;
    } finally {
      delete dialog.dataset.busy;
      if (form.isConnected) dialog.querySelectorAll("button,input").forEach(el=>el.disabled=false);
    }
  };
}

function bytes(value) {
  if (value==null) return "暂无数据";
  const units=["B","KiB","MiB","GiB","TiB","PiB"];
  let i=0;
  while (value>=1024 && i<units.length-1) {i++;value/=1024}
  return `${Number(value.toFixed(2))} ${units[i]}`;
}

const series=[
  ["cpuPercent","CPU",value=>`${value.toFixed(1)}%`,"#167669"],
  ["memoryBytes","内存",bytes,"#285cc4"],
  ["diskBytes","容器可写层",bytes,"#8a5b19"],
  ["rxBytesPerSecond","入站速率",value=>bytes(value)+"/s","#436a8c"],
  ["txBytesPerSecond","出站速率",value=>bytes(value)+"/s","#b0435e"]
];
function plot(canvas,items,key,color) {
  const ctx=canvas.getContext("2d");
  const w=canvas.width,h=canvas.height;
  const max=Math.max(...items.map(item=>item[key]||0),1);
  const start=Date.parse(items[0].collectedAt);
  const duration=Math.max(1,Date.parse(items.at(-1).collectedAt)-start);
  ctx.lineWidth=1;
  ctx.strokeStyle="#dce3ee";
  for (let y=6;y<h;y+=(h-12)/2) {
    ctx.beginPath();ctx.moveTo(0,y);ctx.lineTo(w,y);ctx.stroke();
  }
  ctx.strokeStyle=ctx.fillStyle=color;
  ctx.lineWidth=3;
  ctx.beginPath();
  let previous=0;
  for (const item of items) {
    if (item[key]==null) {previous=0;continue}
    const stamp=Date.parse(item.collectedAt);
    const x=items.length===1?w/2:5+(stamp-start)/duration*(w-10);
    const y=h-6-(item[key]/max)*(h-12);
    if (previous && stamp-previous<60000) ctx.lineTo(x,y);
    else {ctx.moveTo(x,y);ctx.fillRect(x-2,y-2,4,4)}
    previous=stamp;
  }
  ctx.stroke();
}

async function metrics(id) {
  const env=state.envs.find(e=>e.id===id);
  openDialog(`资源监控 · ${env?.name || id}`,`<div id="fleet-metrics">正在读取监控数据...</div>`,
    `<div class="log-tools"><select id="fleet-range" aria-label="采样时段">
      <option value="120">近 120 次</option><option value="720">近 720 次</option>
      <option value="5760">近 24 小时</option></select>${tool("fleet-refresh","refresh-cw","刷新监控")}</div>`);
  const root=$("#fleet-metrics"), dialog=$("#dialog"), range=$("#fleet-range");
  let version=0, timer;
  async function refresh() {
    clearTimeout(timer);
    if (!root.isConnected || !dialog.open) return;
    const seq=++version;
    try {
      const data=await request(`${envPath(id)}/metrics?limit=${range.value}`);
      if (seq!==version || !root.isConnected || !dialog.open) return;
      const items=data.items, last=items.at(-1);
      const traffic=`<div class="fleet-month"><strong>${esc(data.month)} · UTC</strong>
        <span>入站 ${bytes(data.rxBytes)}</span><span>出站 ${bytes(data.txBytes)}</span></div>`;
      if (!last) {
        root.innerHTML=traffic+"<small>暂无监控样本</small>";
        return;
      }
      const status=({RUNNING:"运行中",STOPPED:"已停止",MISSING:"容器缺失",UNHEALTHY:"健康检查失败"})[last.state];
      root.innerHTML=traffic+`<div class="fleet-time"><small>${time(items[0].collectedAt)} 至 ${time(last.collectedAt)}</small>
        <strong>${esc(status)}</strong></div>`+series.map(([key,title,format])=>{
        const value=last[key]==null?"暂无数据":format(last[key]);
        return `<figure><figcaption>${title}<strong>${value}</strong></figcaption>
          <canvas width="960" height="110" data-series="${key}" aria-label="${title}：${value}"></canvas></figure>`;
      }).join("");
      for (const [key,,,color] of series) plot($(`[data-series="${key}"]`,root),items,key,color);
    } catch(e) {
      if (seq===version && root.isConnected) root.textContent=e.message;
    } finally {
      if (seq===version && root.isConnected && dialog.open) timer=setTimeout(refresh,15000);
    }
  }
  range.onchange=refresh;
  $('[data-action="fleet-refresh"]',dialog).onclick=event=>{event.stopPropagation();refresh()};
  dialog.addEventListener("close",()=>clearTimeout(timer),{once:true});
  await refresh();
}

export function fleetButtons(env) {
  return env.status.nodeId?tool("fleet-metrics","activity","资源监控",env.id):"";
}

export async function fleetAction(name,value) {
  if (name==="fleet-metrics") return metrics(value);
  if (name==="fleet-add") return nodeForm(name);
  const node=nodes.find(n=>n.id===value);
  if (!node) throw new Error("找不到该节点，请刷新");
  if (name==="fleet-info") return info(node);
  if (["fleet-edit","fleet-rotate","fleet-disable"].includes(name)) nodeForm(name,node);
}
