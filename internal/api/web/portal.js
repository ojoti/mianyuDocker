const $=selector=>document.querySelector(selector);
const esc=value=>String(value??"").replace(/[&<>"']/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;"}[c]));
const icon=id=>`<svg aria-hidden="true"><use href="/portal/icons.svg#${id}"/></svg>`;
const phases={PENDING:"待处理",SCHEDULING:"调度中",PULLING_IMAGE:"拉取镜像",PROVISIONING:"启动中",RUNNING:"运行中",STOPPING:"停止中",
  STOPPED:"已停止",UPDATING:"更新中",EXPIRING:"回收中",FAILED:"失败",DELETING:"删除中",DELETED:"已删除"};
const reasons={TRAFFIC:"本月流量已用完",EXPIRED:"已到期",FROZEN:"已冻结",DISABLED:"已停用",CLOSED:"已关闭"};
const actions={start:["启动","play"],stop:["停止","square"],restart:["重启","rotate-cw"],reinstall:["重装","refresh-cw"],
  metrics:["监控","activity"],backups:["备份","database"],backup:["创建备份","plus"],restore:["恢复","rotate-ccw"]};
const time=value=>new Date(value).toLocaleString("zh-CN",{hour12:false});
const number=value=>new Intl.NumberFormat("zh-CN",{maximumFractionDigits:2}).format(value);
const notice=$("#notice"), dialog=$("dialog");
let active=false, serial=0, timer, orders=[];
let cursors=[""],next="",jobTimer;
const jobs=new Map();
let logoURL="";
function showBrand({name="mianyuDocker",accent="blue",logo}={}){
  if(logoURL)URL.revokeObjectURL(logoURL);
  logoURL=logo?URL.createObjectURL(new Blob([Uint8Array.from(atob(logo),v=>v.charCodeAt(0))],{type:"image/png"})):"";
  $("header img").src=logoURL||"/portal/mark.png";
  $("header strong").textContent=name;
  document.title=`我的环境 · ${name}`;
  document.documentElement.dataset.accent=accent;
}

async function api(path,method="GET",body,etag){
  const headers={"X-Mianyu-Portal":"1"};
  if(etag)headers["If-Match"]=etag;
  if(body)headers["Content-Type"]="application/json";
  if(method==="POST")headers["Idempotency-Key"]=Array.from(crypto.getRandomValues(new Uint8Array(16)),x=>x.toString(16).padStart(2,"0")).join("");
  let res;
  try{
    res=await fetch(`/portal/${path}`,{method,headers,body:body?JSON.stringify(body):undefined,credentials:"same-origin",
      cache:"no-store",signal:AbortSignal.timeout(15000)});
  }catch{throw new Error("连接失败，请检查网络后重试。")}
  if(!res.ok){
    if(res.status===401) signOut();
    const msg={401:"登录链接或会话已失效，请从业务系统重新进入。",403:"无权操作该环境。",409:"环境状态已变化，请刷新后重试。",412:"配置已更改，请刷新后重试。",429:"操作过于频繁，请稍后重试。"};
    throw new Error(msg[res.status]||"请求未完成，请稍后重试。");
  }
  return res.status===204?null:res.json();
}

function signOut(){
  showBrand();
  active=false;
  serial++;
  clearTimeout(timer);
  clearTimeout(jobTimer);
  jobs.clear();
  cursors=[""];next="";
  $("#pager").hidden=true;
  dialog.close();
  $("#detail").replaceChildren();
  orders=[];
  $("#orders").replaceChildren();
  $("#quota").replaceChildren();
  $("#user").textContent="";
  $("#logout").hidden=$("#refresh").hidden=true;
  notice.textContent="已退出登录。";
}

function item(o){
  const p=o.product, usage=(o.rxBytes+o.txBytes)/1073741824, limit=o.trafficLimitGiB;
  const button=action=>`<button data-action="${action}" data-id="${esc(o.environmentId)}">${icon(actions[action][1])}${actions[action][0]}</button>`;
  const controls=button("metrics")+(o.suspension||!["RUNNING","STOPPED"].includes(o.phase)?"":(o.hasVolume?button("backups"):"")+button("reinstall")+
    (o.phase==="RUNNING"?button("restart")+button("stop"):button("start")));
  const pair=(key,val,wide=false)=>`<div${wide?' class="wide"':""}><dt>${key}</dt><dd>${val}</dd></div>`;
  const endpoints=(o.endpoints||[]).filter(ep=>ep.hostPort).map(ep=>
    `${esc(ep.name)} · ${esc(ep.host)}:${esc(ep.hostPort)}/${esc(ep.protocol)}${ep.exposure==="PROJECT"?"（仅宿主机）":""}`);
  const meter=limit?`<progress aria-label="月流量" value="${Math.min(usage,limit)}" max="${limit}"></progress>${usage>=limit*0.8?"<small>已使用至少 80%</small>":""}`:"";
  const expiring=Date.parse(o.expiresAt)-Date.now();
  return `<article>
    <div class="row">${icon("box")}<h2>${esc(o.name)}</h2>
      <span class="state ${o.phase==="RUNNING"?"running":o.phase==="FAILED"?"warning":""}">${esc(phases[o.phase]||o.phase)}</span>
      ${o.suspension?`<span class="state warning">${esc(reasons[o.suspension])}</span>`:""}
      <span class="space"></span><div class="tools">${controls}</div></div>
    <dl>
      ${pair("套餐",`${esc(p.name)}<small>${p.cpu} 核 · ${p.memoryMiB} MiB · <span>${p.diskGiB?p.diskGiB+" GiB":"只读"}</span>${p.volumeGiB?` · ${p.volumeGiB} GiB 卷`:""}</small>
        ${o.pendingProduct?`<small>待生效：${esc(o.pendingProduct.name)}</small>`:""}`)}
      ${pair("本月流量（收发合计）",`${number(usage)} GiB / ${limit?limit+" GiB":"不限"}${meter}`)}
      ${pair("到期时间",`${time(o.expiresAt)}${o.suspension==="EXPIRED"?`<small>${time(o.purgeAt)} 回收</small>`:expiring>0&&expiring<=259200000?"<small>即将到期</small>":""}`)}
      ${pair("业务订单号",esc(o.orderId))}
      ${endpoints.length?pair("访问端点",endpoints.join("<br>"),true):""}
    </dl></article>`;
}

async function refresh(){
  clearTimeout(timer);
  const current=++serial;
  $("#refresh").disabled=true;
  try{
    const {items,customer,used,nextCursor}=await api(`orders?sort=latest&limit=10&cursor=${encodeURIComponent(cursors.at(-1))}`);
    if(current!==serial)return;
    next=nextCursor;
    $("#pager").hidden=cursors.length===1&&!next;
    $("#prev").disabled=cursors.length===1;
    $("#next").disabled=!next;
    $("#current").textContent=`第 ${cursors.length} 页`;
    active=true;
    $("#logout").hidden=$("#refresh").hidden=false;
    $("#user").textContent=customer.name;
    const q=customer.quota;
    orders=items;
    const stat=(label,amount,limit,unit)=>`<span><small>${label}</small>${number(amount)} <small class="unit">${unit} / ${limit?number(limit)+" "+unit:"不限"}</small></span>`;
    $("#quota").innerHTML=stat("环境数",used.environments,q.environments,"个")+stat("CPU",used.cpuMilli/1000,q.cpuMilli/1000,"核")+
      stat("内存",used.memoryMiB,q.memoryMiB,"MiB")+stat("磁盘总额",used.ephemeralDiskGiB,q.ephemeralDiskGiB,"GiB");
    $("#orders").innerHTML=orders.map(item).join("");
    notice.textContent=orders.length?"":cursors.length>1?"本页暂无环境。":"当前账户暂无环境。";
  }catch(e){if(current===serial||!active)notice.textContent=e.message}
  finally{
    if(current===serial){
      $("#refresh").disabled=false;
      const busy=orders.some(o=>!["RUNNING","STOPPED","FAILED"].includes(o.phase));
      if(active&&!document.hidden)timer=setTimeout(refresh,busy?2500:20000);
    }
  }
}

$("#prev").onclick=()=>{if(cursors.length>1){cursors.pop();refresh()}};
$("#next").onclick=()=>{if(next){cursors.push(next);next="";refresh()}};

function chart(samples,label,key,unit,scale=1){
  const values=samples.map(item=>item[key]/scale);
  const max=Math.max(...values,0.001);
  const series=values.length===1?[values[0],values[0]]:values;
  const points=series.map((value,i)=>`${i*400/(series.length-1)},${58-value*56/max}`).join(" ");
  return `<figure><figcaption>${label}<strong>${number(values.at(-1))} ${unit}</strong></figcaption>
    <svg class="chart" viewBox="0 0 400 60" preserveAspectRatio="none" role="img" aria-label="${label}趋势">
      <polyline points="${points}"/></svg></figure>`;
}

async function details(action,order){
  const id=order.environmentId,base=`environments/${encodeURIComponent(id)}`;
  const detail=$("#detail");
  const content=document.createElement("div");
  detail.replaceChildren(content);
  $("#confirm").hidden=true;
  $("#cancel").textContent="关闭";
  $("#prompt").textContent=`${order.name} · ${actions[action][0]}`;
  $("#impact").textContent="读取中…";
  if(!dialog.open)dialog.showModal();
  try{
    const result=await api(`${base}/${action}`);
    if(!active||!dialog.open||!content.isConnected)return;
    const items=result.items;
    if(action==="metrics"){
      $("#impact").textContent=items.length?`${time(items[0].collectedAt)} 至 ${time(items.at(-1).collectedAt)}`:"暂无采样";
      if(items.length)content.innerHTML=chart(items,"CPU","cpuPercent","%")+chart(items,"内存","memoryBytes","MiB",1048576)
        +chart(items,"入站","rxBytesPerSecond","KiB/s",1024)+chart(items,"出站","txBytesPerSecond","KiB/s",1024);
      return;
    }
    let message=order.phase==="STOPPED"?"恢复将覆盖持久卷内同名文件。":"运行中仅支持文件级备份，恢复前请停机。";
    const job=jobs.get(id);
    if(job){
      const {status}=await api(`${base}/jobs/${encodeURIComponent(job)}`);
      if(!active||!dialog.open||!content.isConnected)return;
      if(status==="QUEUED"||status==="RUNNING"){
        $("#impact").textContent=status==="QUEUED"?"备份任务排队中…":"正在处理数据…";
        jobTimer=setTimeout(()=>{if(dialog.open&&content.isConnected)details(action,order)},2500);
        return;
      }
      jobs.delete(id);
      message=status==="SUCCEEDED"?"任务成功。":"任务失败，请联系管理员核查。";
    }
    $("#impact").textContent=message;
    content.innerHTML=`<button data-command="backup">${icon("plus")}创建备份</button>`+items.map(b=>`<div class="row">
      <span>${time(b.createdAt)}<small>${number(b.size/1048576)} MiB</small></span>
      ${order.phase==="STOPPED"?`<button data-command="restore" data-backup="${esc(b.id)}">${icon("rotate-ccw")}恢复</button>`:""}</div>`).join("");
    content.onclick=event=>{
      const el=event.target.closest("[data-command]");
      if(el)confirmChange(order,el.dataset.command,el.dataset.backup);
    };
  }catch(e){if(content.isConnected)$("#impact").textContent=e.message}
}

function confirmChange(order,action,backupId){
  const id=order.environmentId;
  $("#detail").replaceChildren();
  $("#cancel").textContent="取消";
  $("#confirm").hidden=false;
  $("#prompt").textContent=`${actions[action][0]} ${order.name}？`;
  $("#impact").textContent={start:"将按当前套餐启动环境。",stop:"服务将中断。到期时间和已占用的额度不变。",restart:"服务将短暂中断，重启后端口可能变化。",
    reinstall:"将重建容器并丢失所有临时文件，保留持久卷及到期时间。",backup:"仅备份持久卷中的文件。",restore:`将用 ${backupId} 覆盖持久卷中的同名文件，无法自动撤销。`}[action];
  $("#confirm").onclick=async()=>{
    $("#confirm").disabled=true;
    try{
      const result=await api(`environments/${encodeURIComponent(id)}/actions/${action}`,"POST",
        backupId?{backupId}:undefined,action==="reinstall"?`"revision-${order.revision}"`:undefined);
      if(!active)return;
      if(result.id){
        jobs.set(id,result.id);
        if(dialog.open)await details("backups",order);
      }else{dialog.close();await refresh()}
    }catch(e){notice.textContent=e.message;dialog.close()}
    finally{$("#confirm").disabled=false}
  };
  if(!dialog.open)dialog.showModal();
}

$("#orders").onclick=event=>{
  const el=event.target.closest("[data-action]");
  if(!el||!active)return;
  const {action,id}=el.dataset;
  const order=orders.find(o=>o.environmentId===id);
  if(!order||!Object.hasOwn(actions,action))return;
  if(action==="metrics"||action==="backups")return details(action,order);
  confirmChange(order,action);
};
dialog.onclose=()=>clearTimeout(jobTimer);
$("#cancel").onclick=()=>dialog.close();
$("#refresh").onclick=refresh;
$("#logout").onclick=async()=>{
  try{await api("logout","POST");signOut()}catch(e){notice.textContent=e.message}
};
document.addEventListener("visibilitychange",()=>{
  if(document.hidden)clearTimeout(timer);
  else if(active)refresh();
});
async function init(){
  const ticket=new URLSearchParams(location.hash.slice(1)).get("ticket");
  if(location.hash)history.replaceState(null,"",location.pathname);
  if(ticket){
    try{await api("login","POST",{ticket})}
    catch(e){notice.textContent=e.message;return}
  }
  await refresh();
  if(active){
    const current=serial;
    try{
      const brand=await api("brand");
      if(current===serial&&active)showBrand(brand);
    }catch{if(current===serial)showBrand()}
  }
}
init();
