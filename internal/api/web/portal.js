const $=selector=>document.querySelector(selector);
const esc=value=>String(value??"").replace(/[&<>"']/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;"}[c]));
const icon=id=>`<svg aria-hidden="true"><use href="/portal/icons.svg#${id}"/></svg>`;
const phases={PENDING:"待处理",SCHEDULING:"调度中",PULLING_IMAGE:"拉取镜像",PROVISIONING:"启动中",RUNNING:"运行中",STOPPING:"停止中",
  STOPPED:"已停止",UPDATING:"更新中",EXPIRING:"回收中",FAILED:"失败",DELETING:"删除中",DELETED:"已删除"};
const reasons={TRAFFIC:"本月流量已用完",EXPIRED:"已到期",DISABLED:"已停用",CLOSED:"已关闭"};
const actions={start:["启动","play"],stop:["停止","square"],restart:["重启","rotate-cw"]};
const time=value=>new Date(value).toLocaleString("zh-CN",{hour12:false});
const number=value=>new Intl.NumberFormat("zh-CN",{maximumFractionDigits:2}).format(value);
const notice=$("#notice"), dialog=$("dialog");
let active=false, serial=0, timer, orders=[];

async function api(path,method="GET",body){
  const headers={"X-Mianyu-Portal":"1"};
  if(body)headers["Content-Type"]="application/json";
  if(method==="POST")headers["Idempotency-Key"]=Array.from(crypto.getRandomValues(new Uint8Array(16)),x=>x.toString(16).padStart(2,"0")).join("");
  let res;
  try{
    res=await fetch(`/portal/${path}`,{method,headers,body:body?JSON.stringify(body):undefined,credentials:"same-origin",
      cache:"no-store",signal:AbortSignal.timeout(15000)});
  }catch{throw new Error("连接失败，请检查网络后重试。")}
  if(!res.ok){
    if(res.status===401) signOut();
    const msg={401:"登录链接或会话已失效，请从业务系统重新进入。",403:"无权操作该环境。",409:"环境状态已变化，请刷新后重试。"};
    throw new Error(msg[res.status]||"请求未完成，请稍后重试。");
  }
  return res.status===204?null:res.json();
}

function signOut(){
  active=false;
  serial++;
  clearTimeout(timer);
  dialog.close();
  orders=[];
  $("#orders").replaceChildren();
  $("#quota").replaceChildren();
  $("#user").textContent="";
  $("#logout").hidden=$("#refresh").hidden=true;
  notice.textContent="已退出登录。";
}

function item(o){
  const p=o.product, usage=(o.rxBytes+o.txBytes)/1073741824;
  const button=action=>`<button data-action="${action}" data-id="${esc(o.environmentId)}">${icon(actions[action][1])}${actions[action][0]}</button>`;
  const controls=o.suspension?"":o.phase==="RUNNING"?button("restart")+button("stop"):o.phase==="STOPPED"?button("start"):"";
  const pair=(key,val,wide=false)=>`<div${wide?' class="wide"':""}><dt>${key}</dt><dd>${val}</dd></div>`;
  const endpoints=(o.endpoints||[]).filter(ep=>ep.hostPort).map(ep=>
    `${esc(ep.name)} · ${esc(ep.host)}:${esc(ep.hostPort)}/${esc(ep.protocol)}${ep.exposure==="PROJECT"?"（仅宿主机）":""}`);
  const meter=p.trafficGiB?`<progress aria-label="月流量" value="${Math.min(usage,p.trafficGiB)}" max="${p.trafficGiB}"></progress>`:"";
  return `<article>
    <div class="row">${icon("box")}<h2>${esc(o.name)}</h2>
      <span class="state ${o.phase==="RUNNING"?"running":o.phase==="FAILED"?"warning":""}">${esc(phases[o.phase]||o.phase)}</span>
      ${o.suspension?`<span class="state warning">${esc(reasons[o.suspension])}</span>`:""}
      <span class="space"></span><div class="tools">${controls}</div></div>
    <dl>
      ${pair("套餐",`${esc(p.name)}<small>${p.cpu} 核 · ${p.memoryMiB} MiB · <span>${p.diskGiB?p.diskGiB+" GiB":"只读"}</span></small>`)}
      ${pair("本月流量（收发合计）",`${number(usage)} GiB / ${p.trafficGiB?p.trafficGiB+" GiB":"不限"}${meter}`)}
      ${pair("到期时间",`${time(o.expiresAt)}${o.suspension==="EXPIRED"?`<small>${time(o.purgeAt)} 回收</small>`:""}`)}
      ${pair("业务订单号",esc(o.orderId))}
      ${endpoints.length?pair("访问端点",endpoints.join("<br>"),true):""}
    </dl></article>`;
}

async function refresh(){
  clearTimeout(timer);
  const current=++serial;
  $("#refresh").disabled=true;
  try{
    const data=[];
    let cursor="", customer;
    do{
      const result=await api(`orders?limit=200&cursor=${encodeURIComponent(cursor)}`);
      if(current!==serial)return;
      customer=result.customer;
      data.push(...result.items);
      cursor=result.nextCursor;
    }while(cursor);
    active=true;
    $("#logout").hidden=$("#refresh").hidden=false;
    $("#user").textContent=customer.name;
    const q=customer.quota;
    orders=data.filter(o=>o.phase!=="DELETED").sort((a,b)=>Date.parse(b.createdAt)-Date.parse(a.createdAt));
    const total=field=>orders.reduce((sum,o)=>sum+o.product[field],0);
    const stat=(label,amount,limit,unit)=>`<span><small>${label}</small>${number(amount)} <small class="unit">${unit} / ${limit?number(limit)+" "+unit:"不限"}</small></span>`;
    $("#quota").innerHTML=stat("环境数",orders.length,q.environments,"个")+stat("CPU",total("cpu"),q.cpuMilli/1000,"核")+
      stat("内存",total("memoryMiB"),q.memoryMiB,"MiB")+stat("临时磁盘",total("diskGiB"),q.ephemeralDiskGiB,"GiB");
    $("#orders").innerHTML=orders.map(item).join("");
    notice.textContent=orders.length?"":"当前账户暂无环境。";
  }catch(e){if(current===serial||!active)notice.textContent=e.message}
  finally{
    if(current===serial){
      $("#refresh").disabled=false;
      const busy=orders.some(o=>!["RUNNING","STOPPED","FAILED"].includes(o.phase));
      if(active&&!document.hidden)timer=setTimeout(refresh,busy?2500:20000);
    }
  }
}

$("#orders").onclick=event=>{
  const el=event.target.closest("[data-action]");
  if(!el||!active)return;
  const {action,id}=el.dataset;
  const order=orders.find(o=>o.environmentId===id);
  if(!order||!Object.hasOwn(actions,action))return;
  $("#prompt").textContent=`${actions[action][0]} ${order.name}？`;
  $("#impact").textContent={start:"将按当前套餐启动环境。",stop:"服务将中断。到期时间和已占用的额度不变。",restart:"服务将短暂中断，重启后端口可能变化。"}[action];
  $("#confirm").onclick=async()=>{
    $("#confirm").disabled=true;
    try{
      await api(`environments/${encodeURIComponent(id)}/actions/${action}`,"POST");
      if(active)await refresh();
    }catch(e){notice.textContent=e.message}
    finally{$("#confirm").disabled=false;dialog.close()}
  };
  dialog.showModal();
};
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
}
init();
