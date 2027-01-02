import { $, badge, copy, cores, empty, esc, icon, memory, option, pair, request, state, time, toast, tool } from "./core.js";
import { openDialog } from "./forms.js";
import { table } from "./views.js";
import { settingsExtras } from "./workspace.js";

const dialog=$("#dialog");
let records=[], logKey="", cursors=[""], filter="", version=0;
const text=(name,label,value="",attrs="")=>`<label>${label}<input name="${name}" value="${esc(value)}" ${attrs}></label>`;
const number=(name,label,value,min,max,step=1)=>text(name,label,value,`type="number" min="${min}" max="${max}" step="${step}" required`);
const check=(name,label,value,disabled=false)=>`<label class="check"><input type="checkbox" name="${name}" ${value?"checked":""} ${disabled?"disabled":""}>${esc(label)}</label>`;
const button=(name,id,title,glyph,extra="")=>tool("admin-"+name,glyph,title,id,extra);
const lines=v=>String(v||"").split(/[\n,，\s]+/).filter(Boolean);
const route=(view,id)=>`/admin/${view}${id?"/"+encodeURIComponent(id):""}`;
const reload=()=>window.dispatchEvent(new Event("admin-change"));

function editor(title,fields,save,submit="保存",danger=false) {
  openDialog(title,`<form id="admin-form">${fields}<div role="alert" class="form-error"></div></form>`,
    `<button data-action="close">取消</button><button type="submit" form="admin-form" class="${danger?"danger":"primary"}">${esc(submit)}</button>`);
  const form=$("#admin-form");
  form.onsubmit=async event=>{
    event.preventDefault();
    if(dialog.dataset.busy)return;
    const data=new FormData(form);
    const error=$(".form-error",form);
    dialog.dataset.busy="1";
    const confirm=$("button[type=submit]",dialog);
    confirm.disabled=true;
    try {
      const result=await save(data);
      if(!form.isConnected)return;
      if(result?.secret){
        openDialog("客户端已创建",`<dl>${pair("客户端 ID",copy(result.id))}${pair("一次性密钥",copy(result.secret))}</dl>`,
          `<button class="primary" data-action="close">完成</button>`);
      } else {
        dialog.close();
        toast("已保存");
      }
      reload();
    }catch(e){
      error.textContent=e.message;
      error.scrollIntoView({block:"nearest"});
    }finally{
      delete dialog.dataset.busy;
      confirm.disabled=false;
    }
  };
}

function templates(items){
  const rows=items.map(t=>{
    const p=t.resourcePolicy;
    const use=t.status==="ACTIVE"?`<button class="link" data-action="create" data-value="${esc(t.id)}" ${state.overview.node.status==="READY"?"":"disabled"}>${icon("plus")}使用模板</button>`:"";
    return [
      `<div><button class="link" data-action="admin-edit" data-value="${esc(t.id)}">${esc(t.name)}</button><small>${esc(t.image)}</small></div>`,
      `<div>${badge(t.status)}<small>v${t.version}</small></div>`,
      `<div>${cores(p.minCpuMilli)} 至 ${cores(p.maxCpuMilli)}<small>${memory(p.minMemoryMiB)} 至 ${memory(p.maxMemoryMiB)}</small></div>`,
      `<div>${t.ports.map(p=>`${p.containerPort}/${esc(p.protocol)}`).join("，")||"无端口"}<small>${esc(t.volumePath)||"无持久卷"}</small></div>`,
      `<div>${use}<div class="tools">${button("edit",t.id,"编辑模板","settings-2")}${button("clone",t.id,"复制模板","copy")}
       ${button("history",t.id,"版本历史","history")}${button("toggle",t.id,t.status==="ACTIVE"?"停用":"启用",t.status==="ACTIVE"?"square":"play")}
       ${button("remove",t.id,"删除模板","trash-2","danger-text")}</div></div>`
    ];
  });
  return `<section class="admin-list"><div class="toolbar"><strong>可用 ${items.filter(t=>t.status==="ACTIVE").length} / ${items.length}</strong>
    <div class="spacer"></div><button class="primary" data-action="admin-new">${icon("plus")}新增模板</button></div>
    ${rows.length?table(["模板与镜像","状态","资源范围","端口与存储","操作"],rows):empty("暂无模板")}</section>`;
}

function portRow(p={}) {
  return `<div class="port-row">
    ${text("portName","名称",p.name,'required maxlength="63" placeholder="http"')}
    ${number("port","端口",p.containerPort??8080,1,65535)}
    <label>协议<select name="protocol">${["TCP","UDP"].map(v=>option(v,v,v===p.protocol)).join("")}</select></label>
    <label>发布<select name="exposure">${[["PROJECT","本机"],["NONE","不发布"],["PUBLIC","公网"]].map(([v,n])=>option(v,n,v===p.exposure)).join("")}</select></label>
    <button class="tool danger-text" type="button" title="移除端口" aria-label="移除端口" data-remove-port>${icon("trash-2")}</button></div>`;
}

function templateForm(t={},clone=false){
  const policy=t.resourcePolicy || {};
  const id=clone?null:t.id;
  const health=t.healthCheck;
  const limits=[
    ["minCpuMilli","最低 CPU（m）",100,100,8000,100],["maxCpuMilli","最高 CPU（m）",2000,100,8000,100],
    ["minMemoryMiB","最低内存（MiB）",128,128,32768],["maxMemoryMiB","最高内存（MiB）",4096,128,32768],
    ["minDiskGiB","最小临时磁盘（GiB）",1,1,200],["maxDiskGiB","最大临时磁盘（GiB）",20,1,200],
    ["defaultPids","默认进程上限",256,64,4096]
  ];
  editor(id?`编辑模板 · v${t.version}`:clone?"复制模板":"新增模板",`
    ${id?copy(id):""}
    <div class="grid">${text("name","模板名称",clone?t.name+" 副本":t.name,'required maxlength="120"')}
    ${text("image","镜像",t.image,'required maxlength="512" placeholder="nginx:alpine"')}
    ${text("runAs","UID:GID",t.runAs||"1000:1000",'required pattern="[0-9]+:[0-9]+"')}
    ${text("volumePath","持久卷挂载路径",t.volumePath,'placeholder="/data"')}
    <label>镜像拉取<select name="pullPolicy">${option("IF_NOT_PRESENT","本地缺失时")}${option("ALWAYS","始终拉取",t.pullPolicy==="ALWAYS")}</select></label>
    ${check("active","启用模板",!clone && t.status==="ACTIVE")}</div>
    ${text("description","描述",t.description,'maxlength="2048"')}
    ${text("allowedEnv","普通变量白名单",(t.allowedEnv||[]).join(", "),'placeholder="TZ, APP_ENV"')}
    <h3>${icon("network")}端口<div class="spacer"></div><button type="button" id="add-port" class="tool bordered" title="新增端口" aria-label="新增端口">${icon("plus")}</button></h3>
    <div id="port-list">${(t.ports||[]).map(portRow).join("")}</div>
    <details><summary>启动配置</summary>
    ${text("entryPoint","Entrypoint · JSON 数组",JSON.stringify(t.entryPoint||[]))}
    ${text("command","Command · JSON 数组",JSON.stringify(t.command||[]))}</details>
    <details><summary>资源范围</summary><div class="grid">${limits.map(([k,n,v,...rest])=>number(k,n,policy[k]??v,...rest)).join("")}</div></details>
    <details ${health?"open":""}><summary>HTTP 健康检查</summary>${check("health","启用探测",!!health)}
    <div class="grid">${text("portNameHTTP","端口名称",health?.portName||"http")}${text("path","路径",health?.path||"/")}
    ${number("intervalSeconds","间隔（秒）",health?.intervalSeconds||5,1,60)}${number("timeoutSeconds","超时（秒）",health?.timeoutSeconds||2,1,30)}
    ${number("failureThreshold","失败阈值",health?.failureThreshold||5,1,10)}</div></details>`, data=>{
    const args=key=>{
      let values;
      try{values=JSON.parse(data.get(key)||"[]")}catch{}
      if(!Array.isArray(values)||values.some(v=>typeof v!=="string"))throw new Error(`${key} 需要 JSON 字符串数组`);
      return values;
    };
    const body={name:data.get("name"),description:data.get("description"),image:data.get("image").trim(),runAs:data.get("runAs"),
      volumePath:data.get("volumePath").trim(),pullPolicy:data.get("pullPolicy"),version:id?t.version:0,
      command:args("command"),entryPoint:args("entryPoint"),status:data.has("active")?"ACTIVE":"DISABLED",allowedEnv:lines(data.get("allowedEnv")),
      resourcePolicy:Object.fromEntries(limits.map(([k])=>[k,Number(data.get(k))])),
      ports:data.getAll("portName").map((name,i)=>({name,containerPort:Number(data.getAll("port")[i]),protocol:data.getAll("protocol")[i],exposure:data.getAll("exposure")[i]}))};
    if(data.has("health"))body.healthCheck={type:"HTTP",portName:data.get("portNameHTTP"),path:data.get("path"),
      intervalSeconds:Number(data.get("intervalSeconds")),timeoutSeconds:Number(data.get("timeoutSeconds")),failureThreshold:Number(data.get("failureThreshold"))};
    return request(route("templates",id),{method:id?"PUT":"POST",body});
  },id?"保存新版本":"创建模板");
  $("#add-port").onclick=()=>{
    if($("#port-list").children.length>=10) return toast("最多 10 个端口",true);
    $("#port-list").insertAdjacentHTML("beforeend",portRow());
  };
  $("#port-list").onclick=event=>event.target.closest("[data-remove-port]")?.closest(".port-row").remove();
}

function clients(items){
  const rows=items.map(p=>[
    `<div>${esc(p.name)}${copy(p.id)}</div>`,badge(p.enabled?"ACTIVE":"DISABLED"),
    `<div>${p.scopes.map(v=>`<small>${esc(v)}</small>`).join("")}</div>`,
    `<div>${p.rpm} 次 / 分钟<small>${esc(p.cidrs.join(", "))||"不限来源"}</small></div>`,
    p.builtin?"部署配置":`<div class="tools">${button("edit",p.id,"编辑授权","settings-2")}
      ${button("toggle",p.id,p.enabled?"停用":"启用",p.enabled?"square":"play")}${button("remove",p.id,"撤销客户端","trash-2","danger-text")}</div>`
  ]);
  return `<section class="admin-list"><div class="toolbar"><strong>OAuth 2.0</strong><div class="spacer"></div>
    <button class="primary" data-action="admin-new">${icon("plus")}新建客户端</button></div>
    ${table(["客户端","状态","授权范围","访问策略","操作"],rows)}</section>`;
}

function clientForm(p={enabled:true,scopes:["environment:read"]}){
  const scopes=["environment:read","environment:write","environment:operate","environment:logs","commerce:write"];
  editor(p.id?"编辑客户端":"新建客户端",`
    <div class="grid">${text("name","名称",p.name,'required maxlength="100"')}${number("rpm","每分钟请求上限",p.rpm||600,1,60000)}</div>
    ${text("cidrs","来源网段（CIDR）",p.cidrs?.join(", "),'placeholder="留空不限来源"')}
    <h3>权限</h3><div class="grid">${scopes.map(v=>check(v,v,p.scopes.includes(v))).join("")}</div>
    ${check("enabled","启用客户端",p.enabled)}`, data=>request(route("clients",p.id),{method:p.id?"PUT":"POST",
      body:{name:data.get("name"),rpm:Number(data.get("rpm")),cidrs:lines(data.get("cidrs")),enabled:data.has("enabled"),scopes:scopes.filter(v=>data.has(v))}}));
}

const channelNames={email:"邮件",wecom:"企业微信",dingtalk:"钉钉"};
function settings({settings:s,channels,totp}) {
  const q=s.quota;
  return `<section class="info"><h2>${icon("settings-2")}项目配置<div class="spacer"></div>
    <button data-action="admin-diagnose">${icon("activity")}一键诊断</button></h2>
    <form id="settings-form"><div class="grid">
    ${text("name","控制台名称",s.name,'required maxlength="24"')}
    ${number("ttlSeconds","默认有效期（秒）",s.ttlSeconds,600,2592000)}
    ${number("environments","环境数量上限",q.environments,0,1000000)}
    ${number("cpuMilli","CPU 配额（m）",q.cpuMilli,0,8000000000)}
    ${number("memoryMiB","内存配额（MiB）",q.memoryMiB,0,32768000000)}
    ${number("ephemeralDiskGiB","临时磁盘配额（GiB）",q.ephemeralDiskGiB,0,200000000)}</div>
    <h3>${icon("circle-alert")}告警通知</h3>
    <div class="channels">${Object.entries(channelNames).map(([id,name])=>check(id,channels[id]?name:`${name} · 未配置`,s[id]&&channels[id],!channels[id])).join("")}</div>
    <div class="form-error" role="alert"></div><button type="submit" class="primary">保存设置</button></form></section>
    <section class="info"><h2>${icon("shield-check")}部署策略</h2><dl>
      ${pair("管理员动态口令",totp?"已启用":"未启用")}${pair("公网端口",state.overview.allowPublicPorts?"允许":"禁止")}
      ${pair("Webhook",esc(state.overview.webhookId)||"未配置")}${pair("用户面板",copy(location.origin+"/portal/"))}
    </dl></section>`;
}

async function saveSettings(event){
  event.preventDefault();
  const form=event.currentTarget,data=new FormData(form),submit=$("button",form),err=$(".form-error",form);
  submit.disabled=true;
  err.textContent="";
  try{
    await request("/admin/settings",{method:"PUT",body:{name:data.get("name"),ttlSeconds:Number(data.get("ttlSeconds")),
      ...Object.fromEntries(Object.keys(channelNames).map(k=>[k,data.has(k)])),
      quota:Object.fromEntries(["cpuMilli","memoryMiB","ephemeralDiskGiB","environments"].map(k=>[k,Number(data.get(k))]))}});
    toast("设置已保存");
    reload();
  }catch(e){err.textContent=e.message}
  finally{submit.disabled=false}
}

async function diagnose(){
  const d=await request("/admin/diagnostics");
  if(state.view!=="settings")return;
  const checks=[["数据库迁移",d.migrations,d.migrations>=8],["可调度节点",d.readyNodes,d.readyNodes>0],["可用模板",d.activeTemplates,d.activeTemplates>0],
    ["过期租约",d.expiredLeases,!d.expiredLeases],["超时工具任务",d.expiredTools,!d.expiredTools],["回调投递失败",d.deadWebhooks,!d.deadWebhooks],
    ["HTTPS",d.https?"已配置":"未配置",d.https],["动态口令",d.totp?"已启用":"未启用",d.totp]];
  openDialog(`系统诊断 · v${d.version}`,`<dl>${checks.map(([label,value,ok])=>pair(label,
    `<span class="badge ${ok?"green":"red"}">${icon(ok?"circle-check":"circle-alert")}${esc(value)}</span>`)).join("")}</dl>
    <small>${time(d.checkedAt)}</small>`,`${button("report","","下载诊断报告","download")}<button data-action="close">关闭</button>`);
  $('[data-action="admin-report"]',dialog).onclick=event=>{
    event.stopPropagation();
    const a=document.createElement("a");
    a.download="mianyu-diagnostics.json";
    a.href=URL.createObjectURL(new Blob([JSON.stringify(d,null,2)],{type:"application/json"}));
    a.click();
    setTimeout(()=>URL.revokeObjectURL(a.href),1000);
  };
}

function logs(data,view){
  const audit=view==="audit";
  const rows=(data.items||[]).map(v=>audit?[
    `<div>${esc(v.action)}<small>${esc(v.type)}</small></div>`,
    `<div>${esc(v.actor)}<small>${esc(v.ip)}</small></div>`,esc(v.resource),v.requestId?copy(v.requestId):"-",time(v.time)
  ]:[esc(({ORDER_EXPIRING:"订单将在 3 天内到期",TRAFFIC_80:"月流量已用 80% 以上"})[v.code]||v.code),esc(v.node),esc(v.environment)||"-",
    Object.entries(v.channels||{}).map(([k,v])=>`${esc(channelNames[k])} · ${{SENT:"已发送",FAILED:"失败",PENDING:"待发送"}[v]}`).join("<br>")||"仅记录",time(v.time)]);
  return `<section class="admin-list"><form class="toolbar" id="log-search">
    <label class="field search">${icon("search")}<input name="q" type="search" maxlength="128" value="${esc(filter)}" placeholder="${audit?"操作、资源、请求或操作人":"告警、环境或节点"}"></label>
    <button type="submit">查询</button></form>
    ${rows.length?table(audit?["操作","操作人","资源","请求 ID","时间"]:["告警","节点","环境","通知","时间"],rows):empty(audit?"暂无审计记录":"暂无告警")}
    <div class="pager">第 ${cursors.length} 页<div class="spacer"></div>
    ${cursors.length>1?button("prev","","上一页","chevron-left","bordered"):""}
    ${data.next?button("next",data.next,"下一页","chevron-right","bordered"):""}</div></section>`;
}

export async function showAdminPage(){
  const view=state.view,serial=++version,sessionKey=`${state.session}:${view}`;
  if(logKey!==sessionKey){filter="";cursors=[""];logKey=sessionKey}
  const query=["audit","alerts"].includes(view)?"?"+new URLSearchParams({q:filter,before:cursors.at(-1)}):"";
  const result=await request(route(view)+query);
  if(serial!==version || view!==state.view)return;
  records=result.items||[];
  $("#content").innerHTML=view==="templates"?templates(records):view==="clients"?clients(records):view==="settings"?settings(result):logs(result,view);
  if(view==="settings") {
    $("#settings-form").onsubmit=saveSettings;
    await settingsExtras();
  }
  if($("#log-search"))$("#log-search").onsubmit=event=>{
    event.preventDefault();
    filter=new FormData(event.currentTarget).get("q");
    cursors=[""];
    reload();
  };
}

export async function adminAction(name,id){
  const view=state.view, isTemplate=view==="templates";
  const item=records.find(p=>p.id===id);
  switch(name){
    case "admin-diagnose":return diagnose();
    case "admin-next":cursors.push(id);return reload();
    case "admin-prev":if(cursors.length>1)cursors.pop();return reload();
    case "admin-new":return isTemplate?templateForm():clientForm();
    case "admin-edit":return isTemplate?templateForm(item):clientForm(item);
    case "admin-clone":return templateForm(item,true);
    case "admin-history":{
      const {items}=await request(route(view,id));
      if(view!==state.view)return;
      openDialog("版本历史",`<ol class="events">${items.map(t=>`<li><strong>v${t.version}</strong>${badge(t.status)}
        <div>${esc(t.name)}<small>${esc(t.image)}</small></div>
        <button class="link" data-version="${t.version}">查看配置</button></li>`).join("")}</ol>`);
      for(const b of dialog.querySelectorAll("[data-version]"))b.onclick=()=>{
        const old=items.find(t=>t.version===Number(b.dataset.version));
        openDialog(`模板配置 · v${old.version}`,`<pre>${esc(JSON.stringify(old,null,2))}</pre>`,
          `<button data-action="admin-history" data-value="${esc(id)}">返回</button><button id="restore-template" class="primary">另存为新版本</button>`);
        $("#restore-template").onclick=()=>templateForm({...old,version:item.version,status:"DISABLED"});
      };
      return;
    }
    case "admin-toggle":case "admin-remove":{
      if(!item || item.builtin)return;
      const remove=name==="admin-remove";
      const active=isTemplate?item.status==="ACTIVE":item.enabled;
      const action=remove?"删除":active?"停用":"启用";
      const body=remove?(isTemplate?{version:item.version}:undefined):isTemplate?{...item,status:active?"DISABLED":"ACTIVE"}:{...item,enabled:!active};
      const message=isTemplate?"已有环境保留原版本配置。":active||remove?"此客户端的访问令牌将立即失效。":"此客户端可重新申请令牌。";
      editor(`${action}${isTemplate?"模板":"客户端"}`,`<strong>${esc(item.name)}</strong><p>${message}</p>`,
        ()=>request(route(view,id),{method:remove?"DELETE":"PUT",body}),`确认${action}`,remove||active);
    }
  }
}
