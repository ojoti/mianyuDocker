import { $,badge,copy,cores,empty,envPath,esc,icon,memory,option,pair,projectPath,request,state,time,toast,tool,uid } from "./core.js";
import { openDialog } from "./forms.js";
import { table } from "./views.js";
import { job } from "./tools.js";

const dialog=$("#dialog");
const reload=()=>window.dispatchEvent(new Event("admin-change"));
const post=(path,body,key=uid(),etag)=>request(path,{method:"POST",body,key,etag});
const row=(action,glyph,title,id,extra)=>tool("ws-"+action,glyph,title,id,extra);
const select=(key,label,options)=>`<label>${label}<select name="${key}" required>${options}</select></label>`;
const nodeOptions=(selected,exclude)=>state.overview.nodes.filter(n=>n.status==="READY" && n.id!==exclude)
  .map(n=>option(n.id,n.name||n.id,n.id===selected)).join("");
const envName=(name,id)=>`<button class="link" data-action="detail" data-value="${esc(id)}">${esc(name)}</button>`;

function command(title,fields,submit,work) {
  openDialog(title,`<form class="ws-dialog" id="ws-command">${fields}<div class="form-error" role="alert"></div></form>`,
    `<button data-action="close">取消</button><button type="submit" class="primary" form="ws-command">${submit}</button>`);
  const form=$("#ws-command"),button=$('[form="ws-command"]',dialog);
  const keys=new Map();
  form.onsubmit=async event=>{
    event.preventDefault();
    if(dialog.dataset.busy)return;
    const data=new FormData(form);
    const signature=JSON.stringify([...data]);
    if(!keys.has(signature))keys.set(signature,uid());
    const error=$(".form-error",form);
    error.textContent="";
    dialog.dataset.busy="1";
    button.disabled=true;
    try{
      const done=await work(data,keys.get(signature));
      if(form.isConnected && done!==false)dialog.close();
    }catch(e){error.textContent=e.message}
    finally{delete dialog.dataset.busy;button.disabled=false}
  };
  return form;
}

async function projects(){
  const {items}=await request("/admin/partners");
  command("切换项目",`<label>项目<select name="project">${option("","默认项目",!state.project)}
    ${(items||[]).map(p=>option(p.projectId,`${p.name} · ${p.projectId}${p.enabled?"":"（暂停）"}`,p.projectId===state.project)).join("")}
    </select></label>`,"切换",data=>window.dispatchEvent(new CustomEvent("switch-project",{detail:data.get("project")})));
}

async function clone(id,archive=""){
  const env=await request(envPath(id));
  const volume=!!env.spec.volumePath;
  const backups=volume?(await request(`/admin/environments/${encodeURIComponent(id)}/backups`)).items:[];
  const remote=backups.some(b=>b.currentCold && b.remote);
  const movable=env.status.phase==="STOPPED" && (!volume||remote) && !!nodeOptions("",env.status.nodeId);
  const modes=option("clone","克隆为独立环境",true)+(movable?option("move","迁移并转移域名"):"");
  const form=command("克隆与迁移",`<strong>${esc(env.name)}</strong>
    ${select("mode","操作",modes)}
    <label>目标名称<input name="name" required pattern="[a-z0-9][a-z0-9\\-]{0,62}" maxlength="63" value="${esc(env.name.slice(0,58))}-copy"></label>
    <label>目标节点<select name="node"></select></label>
    ${volume?'<label>数据来源<select name="archive"></select></label>':""}
    <small id="transfer-summary"></small>`,"提交任务",async(data,key)=>{
      const body={name:data.get("name"),nodeId:data.get("node"),backupId:data.get("archive")||"",migrate:data.get("mode")==="move"};
      if(body.migrate && !confirm(`将 ${env.name} 的域名转移到新环境？原环境仍将保留并占用配额。`))return false;
      const result=await post(`${envPath(id)}/actions/clone`,body,key,`"revision-${env.revision}"`);
      window.dispatchEvent(new CustomEvent("accepted",{detail:result}));
    });
  const fields=form.elements;
  function sync(){
    const moving=fields.mode.value==="move";
    fields.node.innerHTML=(moving?"":option("","自动调度"))+nodeOptions("",moving?env.status.nodeId:null);
    if(volume)fields.archive.innerHTML=(!moving&&env.status.phase!=="DELETED"?option("","仅配置，新建空卷"):"")+
      backups.filter(b=>!moving||b.currentCold&&b.remote).map(b=>option(b.id,`${time(b.createdAt)} · ${b.remote?"S3":"本地"}${b.cold?" · 停机":""}`,b.id===archive)).join("");
    $("#transfer-summary").textContent=moving?"停机迁移，保留源环境和原到期时间。":"复制模板、环境变量和资源规格。业务编号与回调不复制。";
    pin();
  }
  function pin(){
    const b=backups.find(b=>b.id===fields.archive?.value);
    fields.node.disabled=false;
    if(b && !b.remote)fields.node.value=b.nodeId;
  }
  fields.mode.onchange=sync;
  if(fields.archive)fields.archive.onchange=pin;
  sync();
}

async function restore(b){
  const form=command("恢复到已停止的环境",`<small>${esc(b.name)} · ${esc(b.volumePath)} · ${time(b.createdAt)}</small>
    <label>搜索<input type="search" id="restore-search" maxlength="128"></label>
    ${select("target","目标环境","")}<small>同名文件会被覆盖，额外文件继续保留。恢复前请另行备份当前卷。</small>`,"恢复数据",
    async(data,key)=>{
      const target=data.get("target");
      if(!confirm(`确认覆盖 ${form.elements.target.selectedOptions[0].textContent} 的同名文件？`))return false;
      const result=await post("/admin/tools",{kind:"RESTORE",environmentId:target,sourceEnvironmentId:b.environmentId,backupId:b.id},key);
      toast(`已提交恢复任务 ${result.id}`);reload();
    });
  let serial=0;
  async function search(){
    const version=++serial;
    form.elements.target.innerHTML="";
    try {
      const filters=new URLSearchParams({limit:100,phase:"STOPPED",q:$("#restore-search",form).value});
      const page=await request(`${projectPath(state.overview.projectId)}/environments?${filters}`);
      if(version!==serial||!form.isConnected)return;
      const items=page.items.filter(e=>e.spec.volumePath===b.volumePath && (b.remote||e.status.nodeId===b.nodeId));
      form.elements.target.innerHTML=option("",items.length?"请选择目标":"没有匹配的已停止环境",true)+items.map(e=>option(e.id,`${e.name} · ${e.status.nodeId}`)).join("");
    }catch(e){$(".form-error",form).textContent=e.message}
  }
  $("#restore-search",form).oninput=search;
  await search();
}

async function route(id){
  const env=await request(envPath(id));
  const ports=env.spec.ports.filter(p=>p.exposure==="PUBLIC"&&p.protocol==="TCP");
  const {zone}=await request("/admin/routes");
  if(!zone)throw new Error("未开启 HTTPS 入口");
  command("绑定 HTTPS 域名",`<strong>${esc(env.name)}</strong>
    <label>域名<input required name="host" maxlength="253" placeholder="app.${esc(zone)}"></label>
    ${select("port","HTTP 端口",ports.map(p=>option(p.name,`${p.name} · ${p.containerPort}`)).join(""))}`,"添加路由",async data=>{
      await post("/admin/routes",{environmentId:id,hostname:data.get("host"),port:data.get("port")});
      location.hash="routes";
    });
}

function bulk(){
  const envs=state.envs.filter(e=>state.selected.has(e.id));
  const options=[["create","批量创建"],["start","启动"],["stop","停止"],["restart","重启"],["migrate","停机迁移"],["delete","删除"]];
  const templates=state.templates.map(t=>option(t.id,t.name)).join("");
  const form=command("批量操作",`<small>已选择 ${envs.length} 个环境</small>
    ${select("action","操作",options.map(([v,n])=>option(v,n,v===(envs.length?"restart":"create"))).join(""))}
    <fieldset class="ws-dialog tool-fields" id="multi-create">
      ${select("template","应用模板",templates)}
      <div class="grid"><label>名称前缀<input name="prefix" required maxlength="58" pattern="[a-z0-9][a-z0-9\\-]*" value="web"></label>
      <label>数量<input type="number" name="count" required min="1" max="20" value="2"></label>
      <label>CPU（核）<input name="cpu" type="number" required min=".1" max="8" step=".1" value=".5"></label>
      <label>内存（MiB）<input name="ram" type="number" required min="128" max="32768" value="512"></label></div></fieldset>
      <fieldset class="tool-fields" id="multi-node">${select("node","迁移目标",nodeOptions())}</fieldset>
      <div id="multi-names">${envs.map(e=>esc(e.name)).join("，")}</div>`,"提交",async(data,key)=>{
    const act=data.get("action"),building=act==="create";
    if(!building&&!envs.length)throw new Error("请先勾选环境");
    if(!building&&!confirm(`确认对所选 ${envs.length} 个环境执行${form.elements.action.selectedOptions[0].textContent}？${act==="delete"?"将永久删除受管数据卷。":""}`))return false;
    const targets=building?Array.from({length:Number(data.get("count"))},(_,i)=>({name:`${data.get("prefix")}-${i+1}`})):envs;
    const result=[];
    for(const [index,env] of targets.entries()){
      try{
        const token=key+"-"+index;
        let accepted;
        if(building){
          const t=state.templates.find(t=>t.id===data.get("template"));
          const requests={cpuMilli:Math.round(Number(data.get("cpu"))*1000),memoryMiB:Number(data.get("ram"))};
          accepted=await post(projectPath(state.overview.projectId)+"/environments",{name:env.name,templateId:t.id,templateVersion:t.version,
            resources:{requests,limits:{...requests,pids:t.resourcePolicy.defaultPids}}},token);
        }else if(act==="delete")accepted=await request(envPath(env.id),{method:"DELETE",key:token});
        else if(act==="migrate"){
          const backups=env.spec.volumePath?(await request(`/admin/environments/${env.id}/backups`)).items:[];
          const backup=backups.find(b=>b.remote&&b.currentCold);
          if(env.status.phase!=="STOPPED" || env.spec.volumePath && !backup)throw new Error("需停止并完成 S3 停机快照");
          accepted=await post(envPath(env.id)+"/actions/clone",{name:env.name.slice(0,54)+"-"+uid().slice(0,7),nodeId:data.get("node"),migrate:true,backupId:backup?.id||""},token,`"revision-${env.revision}"`);
        }else accepted=await post(`${envPath(env.id)}/actions/${act}`,{},token);
        result.push([esc(env.name),`<button class="link" data-action="operation" data-value="${esc(accepted.operationId)}">已受理</button>`]);
      }catch(e){result.push([esc(env.name),esc(e.message)])}
    }
    state.selected.clear();
    openDialog("批量提交结果",table(["环境名称","受理结果"],result));
    reload();return false;
  });
  const update=()=>{
    const action=form.elements.action.value;
    for(const [id,mode] of [["#multi-create","create"],["#multi-node","migrate"]]){
      const el=$(id,form);el.hidden=el.disabled=mode!==action;
    }
    $("#multi-names").hidden=action==="create";
  };
  form.elements.action.onchange=update;
  update();
}

let scope="",query="",offset=0,rows=[],serial=0,jobsOffset=0;
function clearWorkspace(){
  serial++;
  rows=[];
  scope=query="";
  jobsOffset=offset=0;
}
window.addEventListener("signed-out",clearWorkspace);
window.addEventListener("switch-project",clearWorkspace);
const kindNames={BACKUP:"创建",VERIFY_BACKUP:"校验",RESTORE:"恢复",DROP_BACKUP:"删除"};
async function backupHistory(root,v){
  const {items,more}=await request(`/admin/backup-jobs?`+new URLSearchParams({q:query,offset:jobsOffset}));
  if(!root.isConnected||v!==serial)return;
  root.innerHTML=`<h2>${icon("history")}备份任务 · 近 24 小时</h2>`+(items.length?
    table(["环境","操作","状态","提交时间","任务编号"],items.map(j=>[esc(j.name),
      (j.actor==="retention"?"自动清理":kindNames[j.kind])+(j.actor==="schedule"?" · 计划":""),
      badge(j.status,true)+(j.error?`<small>${esc(j.error)}</small>`:""),time(j.createdAt),copy(j.id)])):empty("暂无任务"))+
    `<div class="pager">第 ${jobsOffset/20+1} 页<div class="spacer"></div>${jobsOffset?row("jobs-prev","chevron-left","上一页任务"):""}${more?row("jobs-next","chevron-right","下一页任务"):""}</div>`;
  if(items.some(j=>["RUNNING","QUEUED"].includes(j.status))){
    const poll=()=>{
      if(!root.isConnected||v!==serial||document.hidden)return;
      if(dialog.open||document.activeElement?.closest("#workspace-filter"))setTimeout(poll,2500);
      else reload();
    };
    setTimeout(poll,2500);
  }
}
const listings={
  backups:{cols:["环境","快照","容量","最近恢复","操作"],make:b=>[
    `${envName(b.name,b.environmentId)}<small>${esc(b.nodeId)}</small>`,
    `${time(b.createdAt)}<small>${b.remote?"S3":"节点本地"} · ${b.cold?"停机":"在线或未知"}</small>`,
    `${(b.size/1048576).toFixed(2)} MiB<small>${b.verifiedAt?"已校验":"未校验"} · ${b.scheduled?"计划":"手动"}</small>`,b.restoredAt?time(b.restoredAt):"未恢复",
    `<div class="tools">${row("archive-info","file-text","快照详情",b.id)}${row("restore","rotate-ccw","恢复到环境",b.id)}
    ${row("verify","shield-check","校验备份",b.id)}
    ${row("from-backup","copy","从快照创建",b.id)}${row("discard","trash-2","删除快照",b.id,"danger-text")}</div>`]},
  routes:{cols:["域名","目标环境","端口","状态","操作"],make:d=>[copy(d.hostname),envName(d.name,d.environmentId),esc(d.port),badge(d.phase),row("unbind","trash-2","解绑域名",d.hostname,"danger-text")]},
  copies:{cols:["操作","来源","目标","状态","提交时间"],make:d=>[d.migrate?"迁移":"克隆",esc(d.source),envName(d.target,d.targetId),badge(d.status,true),time(d.createdAt)]},
  deliveries:{cols:["事件 ID","投递状态","已投递次数","创建时间","操作"],make:d=>[copy(d.id),badge(d.status),d.attempts,time(d.createdAt),
    ["PUBLISHED","DEAD"].includes(d.status)?row("replay","rotate-ccw","重新投递",d.id):"处理中"]}
};

export async function showWorkspace(){
  const view=state.view,v=++serial,current=state.session+":"+view;
  if(current!==scope){query="";jobsOffset=offset=0;scope=current}
  const content=$("#content");
  if(view==="market"){
    const data=await request("/admin/templates");
    if(v!==serial || view!==state.view)return;
    rows=data.items;
    content.innerHTML=`<section class="ws-section"><form class="toolbar"><label class="field search">${icon("search")}<input type="search" id="market-query" placeholder="搜索应用或镜像"></label>
      <div class="spacer"></div><button type="button" data-action="ws-preheat">${icon("download")}预热可用镜像</button></form><div id="apps"></div></section>`;
    const filter=()=>{
      const needle=$("#market-query").value.trim().toLowerCase();
      const cards=rows.filter(t=>`${t.name} ${t.image}`.toLowerCase().includes(needle)).map(t=>{
        const active=t.status==="ACTIVE";
        return `<article><div class="tool-line">${icon(t.volumePath?"database":"container")}<strong>${esc(t.name)}</strong>${badge(t.status)}</div>
          <code>${esc(t.image)}</code><small>${cores(t.resourcePolicy.minCpuMilli)} 起 · ${memory(t.resourcePolicy.minMemoryMiB)} 起</small>
          <div class="tool-line"><button data-action="${active?"create":"ws-enable"}" data-value="${esc(t.id)}" ${active&&state.overview.node.status!=="READY"?"disabled":""}>
          ${icon(active?"plus":"play")}${active?"创建环境":"启用模板"}</button></div></article>`;
      });
      $("#apps").innerHTML=cards.join("")||empty("暂无匹配应用");
    };
    $("#market-query").oninput=filter;
    $("form",content).onsubmit=e=>e.preventDefault();
    filter();return;
  }
  const data=await request(`/admin/${view}?`+new URLSearchParams({q:query,offset}));
  if(v!==serial || view!==state.view)return;
  rows=data.items||[];
  if(!rows.length && offset){offset-=20;return showWorkspace()}
  const def=listings[view];
  content.innerHTML=`<section class="ws-section"><form class="toolbar" id="workspace-filter"><label class="field search">${icon("search")}
    <input type="search" maxlength="128" value="${esc(query)}" placeholder="名称、编号或状态" name="q"></label>
    <button type="submit">查询</button><div class="spacer"></div>
    ${view==="routes"?`<small>${data.zone?esc(data.zone):"HTTPS 入口未开启"}</small>`:""}
    ${["routes","backups","copies"].includes(view)?`<button type="button" data-action="ws-pick">${icon("plus")}${({routes:"绑定域名",backups:"创建快照",copies:"克隆或迁移"})[view]}</button>`:""}</form>
    ${rows.length?table(def.cols,rows.map(def.make)):empty("暂无记录")}
    <div class="pager">第 ${offset/20+1} 页<div class="spacer"></div>${offset?row("prev","chevron-left","上一页"):""}${data.more?row("next","chevron-right","下一页"):""}</div></section>`;
  $("#workspace-filter").onsubmit=event=>{event.preventDefault();query=new FormData(event.currentTarget).get("q");jobsOffset=offset=0;reload()};
  if(view==="backups"){
    const history=document.createElement("section");
    history.className="ws-section";
    content.append(history);
    await backupHistory(history,v);
  }
}

let logoURL="";
export function applyBrand(brand) {
  if(logoURL)URL.revokeObjectURL(logoURL);
  logoURL=brand.logo?URL.createObjectURL(new Blob([Uint8Array.from(atob(brand.logo),v=>v.charCodeAt(0))],{type:"image/png"})):"";
  document.documentElement.dataset.accent=brand.accent||"blue";
  for(const img of document.querySelectorAll("#shell .brand img,.aside-end img"))img.src=logoURL||"/assets/mark.png";
}

export async function settingsExtras(){
  const root=document.createElement("div");
  $("#content").append(root);
  const brand=await request("/admin/brand");
  if(!root.isConnected)return;
  root.innerHTML=`<section class="ws-section"><h2>${icon("layers")}品牌外观</h2>
    <form id="brand-form">
      <div class="tool-line palette">${[["blue","蓝色"],["teal","青绿"],["rose","玫红"],["violet","紫色"]].map(([id,title])=>
        `<label title="${title}"><input type="radio" aria-label="${title}" name="accent" value="${id}" ${brand.accent===id?"checked":""}></label>`).join("")}</div>
      <label>项目标志（PNG）<input type="file" accept="image/png" name="logo"></label>
      <div class="tool-line"><label class="check"><input type="checkbox" name="reset">还原默认标志</label><div class="spacer"></div>
      <button type="submit" class="primary">保存外观</button></div></form></section>
      ${state.overview.primary?'<section class="ws-section" id="release-panel"></section>':""}`;
  $("#brand-form",root).onsubmit=async event=>{
    event.preventDefault();
    const form=event.currentTarget,button=$("button",form),data=new FormData(form);
    button.disabled=true;
    try{
      const file=data.get("logo");
      if(file.size>131072)throw new Error("标志文件不能超过 128 KiB");
      let logo=brand.logo||"";
      if(file.size)logo=btoa(Array.from(new Uint8Array(await file.arrayBuffer()),v=>String.fromCharCode(v)).join(""));
      const body={logo:data.has("reset")?"":logo,accent:data.get("accent")};
      await request("/admin/brand",{method:"PUT",body});
      if(!form.isConnected)return;
      applyBrand(body);
      toast("品牌外观已更新");reload();
    }catch(e){toast(e.message,true)}
    finally{button.disabled=false}
  };
  if(state.overview.primary)await updates();
}

async function updates(check=false){
  const panel=$("#release-panel");
  if(!panel)return;
  panel.innerHTML="<small>正在检查版本信息…</small>";
  let u;
  try{u=await request("/admin/updates"+(check?"?check=true":""))}
  catch(e){panel.textContent=e.message;return}
  if(!panel.isConnected)return;
  const processing=["QUEUED","RUNNING"].includes(u.status);
  panel.innerHTML=`<h2>${icon("download")}系统更新</h2><dl>
    ${pair("当前版本","v"+esc(u.current))}
    ${pair("正式版",u.checkError?"暂时无法连接 GitHub":u.latest?"v"+esc(u.latest)+(u.available?" · 可升级":" · 无需升级"):"尚未检查")}
    ${pair("宿主机守护",u.enabled?"在线":"未连接")}
    ${pair("升级任务",u.status==="IDLE"?"暂无任务":badge(u.status,true))}
    ${u.rollback?pair("回滚快照",esc(u.rollback)):""}</dl>
    <div class="tool-line"><button data-action="ws-check">${icon("refresh-cw")}检查更新</button>
    ${u.available?`<button id="update-now" ${processing||!u.enabled?"disabled":""}>升级至 ${esc(u.latest)}</button>`:""}
    ${u.rollback?`<button id="rollback-now" ${processing||!u.enabled?"disabled":""}>${icon("rotate-ccw")}回滚</button>`:""}</div>`;
  for(const btn of panel.querySelectorAll("#update-now,#rollback-now"))btn.onclick=async()=>{
    const back=btn.id==="rollback-now";
    if(!confirm(back?`将平台数据库和镜像回滚至 ${u.rollback}？后续平台数据会被替换，业务卷不会回滚。`:`升级至 ${u.latest}？升级期间服务将短暂中断。`))return;
    btn.disabled=true;
    try{
      await post("/admin/updates",back?{action:"rollback",snapshot:u.rollback,confirm:true}:{action:"upgrade",version:u.latest});
      await updates();
    }catch(e){toast(e.message,true);btn.disabled=false}
  };
  if(processing)setTimeout(()=>{if(panel.isConnected)updates()},5000);
}

function pick(){
  const view=state.view;
  const form=command(({routes:"绑定域名",backups:"创建快照",copies:"克隆或迁移"})[view],
    `<label>搜索环境<input type="search" name="q" maxlength="128"></label>${select("id","环境","")}
    ${view==="backups"?`<label class="check"><input type="checkbox" name="remote">备份到 S3</label>`:""}`,"继续",async(data,key)=>{
      const id=data.get("id");
      if(view==="routes")return route(id);
      if(view==="copies")return clone(id);
      const result=await post("/admin/tools",{kind:"BACKUP",environmentId:id,remote:data.has("remote")},key);
      toast(`已提交备份任务 ${result.id}`);reload();
    });
  let serial=0;
  async function load(){
    const v=++serial;
    form.elements.id.innerHTML="";
    try{
      const params=new URLSearchParams({q:form.elements.q.value,limit:100});
      const {items}=await request(`${projectPath(state.overview.projectId)}/environments?${params}`);
      if(v!==serial||!form.isConnected)return;
      const options=items.filter(e=>["RUNNING","STOPPED"].includes(e.status.phase) && (view==="backups"?!!e.spec.volumePath:
        view==="routes"?e.spec.ports?.some(p=>p.protocol==="TCP"&&p.exposure==="PUBLIC"):!e.orderId));
      form.elements.id.innerHTML=option("",options.length?"请选择环境":"没有匹配的环境",true)+options.map(e=>option(e.id,e.name+" · "+e.status.phase)).join("");
    }catch(e){$(".form-error",form).textContent=e.message}
  }
  form.elements.q.oninput=load;
  return load();
}

function preheat(){
  const images=[...new Set(state.templates.map(t=>t.image))];
  if(!images.length || !nodeOptions())throw new Error("需要在线节点与可用模板");
  command("预热可用镜像",select("node","节点",nodeOptions())+images.map(ref=>`<label class="check">
    <input name="image" type="checkbox" value="${esc(ref)}" checked>${esc(ref)}</label>`).join("")+'<small id="warm-log"></small>',"开始预热",async data=>{
    const chosen=data.getAll("image"),status=$("#warm-log");
    if(!chosen.length)throw new Error("请勾选至少一个镜像");
    const results=[];
    for(const image of chosen){
      if(!status.isConnected)return;
      status.textContent=`${results.length+1} / ${chosen.length} · ${image}`;
      try{
        const result=await job({kind:"IMAGE_PULL",nodeId:data.get("node"),image},()=>status.isConnected);
        if(!result)return;
        results.push([esc(image),"已拉取"]);
      }catch(e){results.push([esc(image),esc(e.message)])}
    }
    openDialog("预热结果",table(["镜像","结果"],results));return false;
  });
}

export async function workspaceAction(name,value){
  const item=rows.find(v=>v.id===value);
  switch(name){
    case "ws-project":return projects();
    case "ws-pick":return pick();
    case "ws-bulk":return bulk();
    case "ws-clone":return clone(value);
    case "ws-route":return route(value);
    case "ws-check":return updates(true);
    case "ws-preheat":return preheat();
    case "ws-from-backup":return clone(item.environmentId,item.id);
    case "ws-restore":return restore(item);
    case "ws-archive-info":return openDialog("快照详情",`<dl>${pair("快照 ID",copy(item.id))}${pair("环境 ID",copy(item.environmentId))}
      ${pair("挂载点",esc(item.volumePath))}${pair("SHA-256",copy(item.digest))}${pair("字节数",item.size)}${pair("最近校验",item.verifiedAt?time(item.verifiedAt):"未校验")}</dl>`);
    case "ws-verify":
      await post("/admin/tools",{kind:"VERIFY_BACKUP",environmentId:item.environmentId,backupId:item.id});break;
    case "ws-jobs-prev":jobsOffset=Math.max(0,jobsOffset-20);return reload();
    case "ws-jobs-next":jobsOffset+=20;return reload();
    case "ws-prev":offset=Math.max(0,offset-20);return reload();
    case "ws-next":offset+=20;return reload();
    case "ws-replay":
      if(!confirm(`重新投递事件 ${value}？接收端将收到原事件 ID。`))return;
      await post(`/admin/deliveries/${encodeURIComponent(value)}/replay`,{attempts:item.attempts});break;
    case "ws-enable":
      if(!confirm(`启用 ${item.name}（${item.image}）？`))return;
      await request(`/admin/templates/${encodeURIComponent(value)}`,{method:"PUT",body:{...item,status:"ACTIVE"}});break;
    case "ws-unbind":
      if(!confirm(`解除 ${value} 的域名路由？`))return;
      await request("/admin/routes/"+encodeURIComponent(value),{method:"DELETE"});break;
    case "ws-discard":
      if(!confirm(`永久删除 ${item.name} 于 ${time(item.createdAt)} 的备份？`))return;
      await post("/admin/tools",{kind:"DROP_BACKUP",environmentId:item.environmentId,backupId:item.id});break;
    default:return;
  }
  toast("操作已提交");reload();
}
