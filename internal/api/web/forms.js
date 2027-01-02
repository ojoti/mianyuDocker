import { $, esc, envPath, icon, option, projectPath, request, state, time, tool, uid, verb } from "./core.js";

const dialog = $("#dialog");

export function openDialog(title, body, footer = "") {
  dialog.innerHTML = `<div class="dialog-head"><h2 id="dialog-title">${esc(title)}</h2>${tool("close","x","关闭")}</div>
    <div class="dialog-body">${body}</div>${footer ? `<div class="dialog-foot">${footer}</div>` : ""}`;
  if (!dialog.open) dialog.showModal();
  $(".dialog-body",dialog).scrollTop = 0;
}

function formDialog(title, contents, submit, prepare, danger = false) {
  openDialog(title,`<form id="command">${contents}<div role="alert" class="form-error"></div></form>`,
    `<button data-action="close">取消</button><button type="submit" form="command" class="${danger?"danger":"primary"}">${submit}</button>`);
  const form = $("#command");
  const keys = new Map();
  form.onsubmit = async event => {
    event.preventDefault();
    if (dialog.dataset.busy) return;
    const error = $(".form-error",form);
    error.textContent = "";
    try {
      const {path,method,body,etag} = prepare(new FormData(form));
      const signature = JSON.stringify([method,path,body,etag]);
      if (!keys.has(signature)) keys.set(signature,uid());
      dialog.dataset.busy = "1";
      dialog.querySelectorAll("button,input,select").forEach(el=>el.disabled=true);
      const result = await request(path,{method,body,etag,key:keys.get(signature)});
      if (!form.isConnected) return;
      dialog.close();
      window.dispatchEvent(new CustomEvent("accepted",{detail:result}));
    } catch (e) {
      error.textContent = e.message + (e.requestId ? `（${e.requestId}）` : "");
      error.scrollIntoView({block:"nearest"});
    } finally {
      delete dialog.dataset.busy;
      if (form.isConnected) dialog.querySelectorAll("button,input,select").forEach(el=>el.disabled=false);
    }
  };
}

dialog.addEventListener("cancel",event=>{if (dialog.dataset.busy) event.preventDefault()});

const number = (name,label,value,min,max,step=1) => `<label>${label}
  <input required type="number" name="${name}" value="${value}" min="${min}" max="${max}" step="${step}"></label>`;
const clamp = (value,min,max) => Math.min(max,Math.max(min,value));

function portOptions(ports, current) {
  return ports.map((port,i)=>{
    const modes = [["PROJECT","仅宿主机访问"],["NONE","不发布"]];
    if (state.overview.allowPublicPorts) modes.push(["PUBLIC","公网访问（无鉴权）"]);
    const exposure=current ? current.find(p=>p.name===port.name)?.exposure || "NONE" : port.exposure==="PUBLIC"?"PROJECT":port.exposure;
    return `<label>${esc(port.name)} · ${port.containerPort}/${esc(port.protocol)}
      <select name="port${i}">${modes.map(([v,n])=>option(v,n,v===exposure)).join("")}</select></label>`;
  }).join("");
}

function fields(template, env) {
  const p = template?.resourcePolicy || {minCpuMilli:100,maxCpuMilli:8000,minMemoryMiB:128,maxMemoryMiB:32768};
  const r = env?.spec.resources.limits;
  const minCPU = Math.ceil(Math.max(100,p.minCpuMilli)/100)/10;
  const maxCPU = Math.floor(Math.min(8000,p.maxCpuMilli)/100)/10;
  const allowDisk = !env && state.overview.nodes.some(n=>n.diskQuota && n.status==="READY") && p.maxDiskGiB>0;
  const cpu = r ? r.cpuMilli/1000 : clamp(.5,minCPU,maxCPU);
  const ram = r ? r.memoryMiB : clamp(512,p.minMemoryMiB,p.maxMemoryMiB);
  const bandwidth=!env && state.overview.nodes.some(n=>n.bandwidth && n.status==="READY");
  const volume=!env && template.volumePath && state.overview.nodes.some(n=>n.volumeQuota && n.status==="READY");
  return `<h3>${icon("cpu")}资源规格</h3><div class="grid">
    ${number("cpu",`CPU（核）<small>${minCPU} 至 ${maxCPU}</small>`,cpu,minCPU,maxCPU,.1)}
    ${number("ram",`内存（MiB）<small>${p.minMemoryMiB} 至 ${p.maxMemoryMiB}</small>`,ram,p.minMemoryMiB,p.maxMemoryMiB)}
    ${number("pids","进程上限",r?.pids ?? p.defaultPids,64,4096)}
    ${allowDisk?number("disk","临时磁盘（GiB）",0,0,p.maxDiskGiB):""}
    ${volume?number("volumeGiB","持久卷上限（GiB）",0,0,200):""}
    ${bandwidth?number("uploadMbps","上行（Mbps）",0,0,1000000)+number("downloadMbps","下行（Mbps）",0,0,1000000):""}
    </div>` + (env ? "" : `
    ${portOptions(template.ports || [])}
    ${template.allowedEnv?.length?`<details><summary>普通环境变量（非密钥）</summary><div class="grid">
      ${template.allowedEnv.map((v,i)=>`<label>${esc(v)}<input name="var${i}" maxlength="4096" autocomplete="off" placeholder="不设置"></label>`).join("")}
      </div></details>`:""}`);
}

export function configure(templateId, env) {
  const templates = state.templates;
  const selected = env ? templates.find(t=>t.id===env.spec.templateId && t.version===env.spec.templateVersion) :
    templates.find(t=>t.id===templateId) || templates[0];
  if (!env && !selected) throw new Error("暂无可用模板");
  const lifecycle = env?.spec.lifecycle;
  const hook = state.overview.webhookId;
  const nodes=state.overview.nodes.filter(n=>n.status==="READY" && !n.maintenance);
  const regions=[...new Set(nodes.map(n=>n.region).filter(Boolean))];
  const basics = env ? `<strong>${esc(env.name)} · v${env.revision}</strong>` : `
    <label>环境名称<input name="name" required maxlength="63" placeholder="例如 web-dev" autocomplete="off"
      pattern="[a-z0-9](?:[a-z0-9\\-]{0,61}[a-z0-9])?" title="1 至 63 个小写字母、数字或连字符，首尾不能为连字符"></label>
    <label>环境模板<select name="template">${templates.map(t=>option(t.id,`${t.name} · v${t.version}`,t===selected)).join("")}</select></label>
    <div class="grid placement"><label>地区<select name="region"><option value="">全部地区</option>${regions.map(n=>option(n,n)).join("")}</select></label>
    <label>节点<select name="nodeId"></select></label></div>`;
  formDialog(env?"修改配置":"创建环境",`${basics}<div id="resources">${fields(selected,env)}</div>
    <h3>${icon("timer")}生命周期</h3><div class="grid">
      ${number("ttl","创建后有效期（秒）",lifecycle?.ttlSeconds ?? state.overview.defaultTTLSeconds ?? 86400,600,2592000)}
      ${number("grace","停止宽限（秒）",lifecycle?.stopGracePeriodSeconds ?? 20,1,300)}
    </div><small id="expiry"></small>
    ${env?"":`<details><summary>业务信息</summary>
      <label>业务编号<input name="clientReferenceId" maxlength="255"></label>
      <label>描述<input name="description" maxlength="2048"></label>
      ${hook?`<label class="check"><input name="webhook" type="checkbox">事件回调 · ${esc(hook)}</label>`:""}</details>`}`,
  env?"保存配置":"确认创建",data=>{
    const template = templates.find(t=>t.id===data.get("template"));
    const requests = {cpuMilli:Math.round(Number(data.get("cpu"))*1000),memoryMiB:Number(data.get("ram"))};
    const disk = env?.spec.resources.limits.ephemeralDiskGiB || Number(data.get("disk"));
    if (disk>0) {
      if (template && disk<template.resourcePolicy.minDiskGiB) throw new Error(`临时磁盘至少为 ${template.resourcePolicy.minDiskGiB} GiB，或设为 0`);
      requests.ephemeralDiskGiB = disk;
    }
    const resources = {requests,limits:{...requests,pids:Number(data.get("pids"))}};
    const lifecycle = {ttlSeconds:Number(data.get("ttl")),stopGracePeriodSeconds:Number(data.get("grace"))};
    if (env) {
      if (Date.parse(env.createdAt)+lifecycle.ttlSeconds*1000<=Date.now()) throw new Error("到期时间必须晚于当前时间");
      return {method:"PATCH",path:envPath(env.id),body:{resources,lifecycle},etag:`"revision-${env.revision}"`};
    }
    const body = {
      name:data.get("name"),templateId:template.id,templateVersion:template.version,resources,lifecycle,
      ports:(template.ports || []).map((port,i)=>({...port,exposure:data.get(`port${i}`)})),
      env:(template.allowedEnv || []).map((name,i)=>({name,value:data.get(`var${i}`)})).filter(v=>v.value!=="")
    };
    body.portCount=body.ports.filter(p=>p.exposure!=="NONE").length;
    for (const k of ["uploadMbps","downloadMbps","volumeGiB"]) if(Number(data.get(k)))body[k]=Number(data.get(k));
    for (const k of ["description","clientReferenceId","region","nodeId"]) if (data.get(k)) body[k]=data.get(k);
    if (data.has("webhook")) body.callback={webhookId:hook};
    return {method:"POST",path:projectPath(state.overview.projectId)+"/environments",body};
  });
  const template = $('[name="template"]',dialog);
  const region = $('[name="region"]',dialog);
  if (region) {
    region.onchange=()=>{
      $('[name="nodeId"]',dialog).innerHTML=option("","自动调度")+nodes.filter(n=>!region.value || n.region===region.value)
        .map(n=>option(n.id,[n.name || n.id,n.line].filter(Boolean).join(" · "))).join("");
    };
    region.onchange();
  }
  if (template) template.onchange = ()=>{$("#resources").innerHTML = fields(templates.find(t=>t.id===template.value))};
  const ttl = $('[name="ttl"]',dialog);
  ttl.oninput = ()=>{
    const created = env ? Date.parse(env.createdAt) : Date.now();
    $("#expiry").textContent = ttl.validity.valid ? `预计自动删除：${time(created + Number(ttl.value)*1000)}` : "有效期为 600 至 2592000 秒";
  };
  ttl.oninput();
  $('[name="name"]',dialog)?.focus();
}

export async function confirmAction(action, target) {
  if (action==="reinstall" || action==="ports") {
    const ports=action==="ports";
    let declared=[];
    if (ports) {
      const panel=$(".loading",dialog);
      const result=await request(`/admin/templates/${encodeURIComponent(target.spec.templateId)}`);
      if (!panel?.isConnected || !dialog.open) return;
      declared=result.items.find(t=>t.version===target.spec.templateVersion)?.ports || [];
      if (!declared.length) return openDialog("端口管理","此模板版本未声明端口。");
    }
    const title=ports?"端口管理":"重装环境";
    formDialog(title,`<strong>${esc(target.name)} · v${target.revision}</strong>
      <p>将重建容器，服务短暂中断，临时数据会丢失。${target.spec.volumePath?"保留持久卷。":"此环境没有持久卷。"}到期时间不变。</p>
      ${portOptions(declared,target.spec.ports||[])}
      <label class="check"><input type="checkbox" required>确认重建容器</label>`,
      ports?"更新端口":"确认重装",data=>({
        method:"POST",path:`${envPath(target.id)}/actions/${action}`,etag:`"revision-${target.revision}"`,
        body:ports?{ports:declared.map((p,i)=>({...p,exposure:data.get(`port${i}`)}))}:{}
      }),true);
    return;
  }
  const retry = action==="retry", remove = action==="delete";
  const title = retry ? `重试${verb(target.type)}` : verb(action.toUpperCase())+"环境";
  const name = retry ? target.environmentName : target.name;
  const message = {
    delete:"容器、网络、持久卷和临时数据将永久删除，此操作无法撤销。",
    stop:"服务将中断。停止后仍占用项目配额，到期时间不变。",
    restart:"服务将短暂中断，重启后访问端口可能变化。",
    start:"将按当前配置启动环境。",retry:"将重新提交该失败操作。"
  }[action];
  formDialog(title,`<strong>${esc(name)}</strong><p>${message}</p>
    ${action==="stop"?number("grace","停止宽限（秒）",target.spec.lifecycle.stopGracePeriodSeconds,1,300):""}`,
  "确认"+title,data=>({
    method:remove?"DELETE":"POST",
    path:retry?`/operations/${encodeURIComponent(target.id)}/actions/retry`:envPath(target.id)+(remove?"":`/actions/${action}`),
    body:action==="stop"?{gracePeriodSeconds:Number(data.get("grace"))}:undefined
  }),remove);
}
