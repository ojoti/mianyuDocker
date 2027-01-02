import { $, badge, copy, empty, esc, icon, memory, option, pair, projectPath, request, state, time, toast, tool, uid } from "./core.js";
import { openDialog } from "./forms.js";
import { showLoading } from "./details.js";

const project = () => projectPath(state.overview.projectId);
const titles = {products:"套餐", customers:"客户", orders:"订单"};
const reasons = {TRAFFIC:"月流量已用完", EXPIRED:"已到期", FROZEN:"已冻结", DISABLED:"已禁用", CLOSED:"已关闭"};
const active = (enabled, on, off) => `<span class="badge ${enabled?"green":"gray"}"><i></i>${enabled?on:off}</span>`;
const link = (action,id,text) => `<button type="button" class="link" data-action="${action}" data-value="${esc(id)}">${esc(text)}</button>`;
const spec = p => `${p.cpu} 核 / ${memory(p.memoryMiB)} / ${p.diskGiB} GiB${p.volumeGiB?` + ${p.volumeGiB} GiB 卷`:""}`;
const traffic = o => `${((o.rxBytes+o.txBytes)/1073741824).toFixed(2)} GiB / ${o.trafficLimitGiB?o.trafficLimitGiB+" GiB":"不限"}`;
const status = o => o.suspension ? active(false,"",reasons[o.suspension]||"已暂停") : badge(o.phase);
const dialog = $("#dialog");
let page = 1, query = "", previous = "", generation = 0, records = [];
let cursors=[""], next="", filter="", debounce, partners=[];
const resetOrders=()=>{page=1;cursors=[""];next=""};
const reloadOrders=()=>showCommercePage().catch(e=>toast(e.message,true));
function clearCommerce(){
  generation++;
  clearTimeout(debounce);
  previous=query=filter="";
  records=[];partners=[];
  resetOrders();
}
window.addEventListener("switch-project",clearCommerce);
window.addEventListener("signed-out",clearCommerce);

function table(view, data) {
  const headers = {
    products:["套餐名称","状态","CPU / 内存 / 磁盘","有效期 / 保留期","操作"],
    customers:["客户名称","状态","CPU / 内存上限","环境 / 磁盘上限","操作"],
    orders:["订单 / 客户","状态","套餐 / 本月流量","到期时间","操作"]
  }[view];
  const q = query.trim().toLowerCase();
  const orders=view==="orders";
  const visible = orders?data:data.filter(item => [item.name,item.productId,item.userId,item.orderId,item.product?.name,item.templateId]
    .some(value=>value?.toLowerCase().includes(q)));
  if (!visible.length && (!orders||page===1)) return empty(q||filter?"没有匹配的记录":`暂无${titles[view]}`);
  const count = Math.ceil(visible.length/10);
  if(!orders) page = Math.max(1,Math.min(count,page));
  const rows = (orders?visible:visible.slice((page-1)*10,page*10)).map(item=>{
    if (view==="orders") {
      const o = item;
      const renew = o.suspension!=="CLOSED" && Date.parse(o.purgeAt)>Date.now();
      const soon=renew && Date.parse(o.expiresAt)>Date.now() && Date.parse(o.expiresAt)-Date.now()<259200000;
      return [`${link("biz-detail",o.orderId,o.orderId)}<small>${esc(o.userId)}</small>`, status(o),
        `${esc(o.product.name)}<small>${traffic(o)}</small>`, `<time>${time(o.expiresAt)}</time>${soon?"<small>即将到期</small>":""}`,
        `<div class="tools">${tool("biz-detail","file-text","订单详情",o.orderId)}
        ${tool("detail","box","环境详情",o.environmentId)}${renew?tool("biz-renew","timer","续费",o.orderId)+tool("biz-adjust","sliders-horizontal","调整订单",o.orderId):""}</div>`];
    }
    const product = view==="products", id = item.productId||item.userId, quota = item.quota;
    return [
      `${link("biz-edit",id,item.name)}<small>${esc(id)}</small>`,
      product ? active(item.available,"上架",item.enabled?"模板失效":"下架") : active(item.enabled,"启用","禁用"),
      product ? `${spec(item)}<small>${esc(item.templateId)}</small>` :
        `${quota.cpuMilli?quota.cpuMilli/1000+" 核":"不限"} / ${quota.memoryMiB?memory(quota.memoryMiB):"不限"}`,
      product ? `${item.durationDays} 天 / ${item.graceDays} 天` :
        `${quota.environments?quota.environments+" 个":"不限"} / ${quota.ephemeralDiskGiB?quota.ephemeralDiskGiB+" GiB":"不限"}`,
      `<div class="tools">${tool("biz-edit","sliders-horizontal","编辑",id)}
        ${item.enabled&&(!product||item.available)?tool("biz-order","plus","快速开通",id):""}
        ${!product&&item.enabled?tool("biz-sso","link","生成一次性登录链接",id):""}
        ${tool("biz-delete","trash-2","删除",id,"danger-text")}</div>`
    ];
  });
  const arrow = (dir,name,glyph,disabled) => `<button class="tool bordered" data-action="biz-${dir}" aria-label="${name}"
    title="${name}" ${disabled?"disabled":""}>${icon(glyph)}</button>`;
  return `<table><thead><tr>${headers.map(h=>`<th>${h}</th>`).join("")}</tr></thead>
    <tbody>${rows.map(row=>`<tr>${row.map((cell,i)=>`<td data-label="${headers[i]}">${cell}</td>`).join("")}</tr>`).join("")}</tbody></table>
    <div class="pager">${orders?"本页":"共"} ${visible.length} 条<div class="spacer"></div>${arrow("prev","上一页","chevron-left",page===1)}
    第 ${page} 页 ${arrow("next","下一页","chevron-right",orders?!next:page===count)}</div>`;
}

export async function showCommercePage(background=false){
  const view = state.view, key = `${state.session}:${project()}:${view}`;
  if (!Object.hasOwn(titles,view)) return;
  if (previous!==key) {clearCommerce();previous=key}
  const version=++generation;
  const params=new URLSearchParams({limit:10,cursor:cursors.at(-1),sort:"latest",q:query,state:filter});
  const result=await request(view==="orders"?`${project()}/orders?${params}`:"/admin/"+view);
  if (view!==state.view||version!==generation) return;
  if (background && (dialog.open || document.activeElement?.id==="biz-search")) return;
  const data=result.items;
  records=data;next=result.nextCursor||"";
  const focused=document.activeElement?.id==="biz-search", pos=focused?document.activeElement.selectionStart:0;
  if (background && $("#biz-rows")) {
    $("#biz-rows").innerHTML=table(view,records);
  } else $("#content").innerHTML=`<section class="admin-list"><div class="toolbar">
    <label class="field search">${icon("search")}<input type="search" id="biz-search" aria-label="搜索${titles[view]}"
    placeholder="搜索" maxlength="128" value="${esc(query)}"></label>
    ${view==="orders"?`<select id="biz-status" aria-label="订单状态">${Object.entries({"":"全部状态",ACTIVE:"有效",EXPIRING:"即将到期",...reasons}).map(([key,label])=>option(key,label,key===filter)).join("")}</select>`:""}
    <div class="spacer"></div>
    ${view==="orders"?`<button data-action="biz-batch">${icon("timer")}批量续费</button>`:""}
    ${view==="customers"?`<button data-action="biz-partners">${icon("network")}代理商</button>`:""}
    <button class="primary" data-action="biz-new">${icon("plus")}${view==="orders"?"快速开通":"新增"+titles[view]}</button></div>
    <div id="biz-rows">${table(view,data)}</div></section>`;
  if(view==="orders"){
    const busy=data.some(o=>!["RUNNING","STOPPED","DELETED","FAILED"].includes(o.phase));
    $("#biz-rows").dataset.busy=busy?"1":"0";
    $("#biz-status").onchange=event=>{filter=event.target.value;resetOrders();reloadOrders()};
  }
  const search=$("#biz-search");
  search.oninput=()=>{
    query=search.value;page=1;
    if(view==="orders"){
      ++generation;
      resetOrders();clearTimeout(debounce);
      debounce=setTimeout(()=>{if(state.view===view&&search.isConnected)reloadOrders()},220);
    } else $("#biz-rows").innerHTML=table(view,records);
  };
  if (focused) {search.focus();search.setSelectionRange(pos,pos)}
}

function form(title,contents,confirm,prepare,danger=false,onSuccess=null) {
  const keys = new Map();
  openDialog(title,`<form id="command">${contents}<div role="alert" class="form-error"></div></form>`,
    `<button data-action="close">取消</button><button class="${danger?"danger":"primary"}" form="command" type="submit">${confirm}</button>`);
  const el=$("#command");
  el.onsubmit=async event=>{
    event.preventDefault();
    if (dialog.dataset.busy) return;
    const error=$(".form-error",el);
    error.textContent="";
    try{
      const [path,method,body]=prepare(new FormData(el));
      const signature=JSON.stringify([path,method,body]);
      if (!keys.has(signature)) keys.set(signature,uid());
      dialog.dataset.busy="1";
      dialog.querySelectorAll("button,input,select").forEach(x=>x.disabled=true);
      const result=await request(path,{method,body,key:keys.get(signature)});
      if (!el.isConnected) return;
      if(!result?.secret)dialog.close();
      if(onSuccess){await onSuccess(result);return}
      toast(result?.operationId?"任务已提交":result?.expiresAt?`已续费至 ${time(result.expiresAt)}`:"已保存");
      if(result?.operationId && !result.action){query=filter="";resetOrders()}
      if (state.view==="orders") window.dispatchEvent(new Event("admin-change"));
      else showCommercePage().catch(e=>toast(e.message,true));
    }catch(e){
      error.textContent=e.message;
      error.scrollIntoView({block:"nearest"});
    }finally{
      delete dialog.dataset.busy;
      if (el.isConnected) dialog.querySelectorAll("button,input,select").forEach(x=>x.disabled=false);
    }
  };
}

const num = (name,label,value,min=0,max=1000000,step=1) => `<label>${label}<input name="${name}" type="number"
  min="${min}" max="${max}" step="${step}" value="${value}" required></label>`;
const idField = (field,label,id) => `<label>${label}<input name="${field}" value="${esc(id)}" required maxlength="96"
  pattern="[a-zA-Z0-9][a-zA-Z0-9_.\\-]{0,95}" ${id?"readonly":""}></label>`;
const enabled = (label,on=true) => `<label class="check"><input type="checkbox" name="enabled" ${on?"checked":""}>${label}</label>`;

function editCatalog(view,item) {
  const p=item||{}, product=view==="products", id=p.productId||p.userId, title=titles[view], q=p.quota||{};
  if(product && !state.templates.length) throw new Error("暂无可用模板");
  const unavailable=p.templateId&&!state.templates.some(t=>t.id===p.templateId);
  const specFields = product ? `
    <label>环境模板<select name="templateId" required>${unavailable?option("",`${p.templateId} 已停用，请重新选择`,true):""}
      ${state.templates.map(t=>option(t.id,t.name,t.id===p.templateId)).join("")}</select></label>
    <h3>${icon("cpu")}资源规格</h3><div class="grid">
      ${num("cpu","CPU（核）",p.cpu??0.5,0.1,8,0.1)}${num("memoryMiB","内存（MiB）",p.memoryMiB??512,128,32768)}
      ${num("diskGiB","临时磁盘（GiB）",p.diskGiB??0,0,200)}${num("portCount","端口数 · 0 随模板",p.portCount??0,0,10)}
      ${num("uploadMbps","上行限速（Mbps）",p.uploadMbps??0)}${num("downloadMbps","下行限速（Mbps）",p.downloadMbps??0)}
      ${num("volumeGiB","持久卷限额（GiB）",p.volumeGiB??0,0,200)}
      ${num("bandwidthMbps","合同带宽（Mbps）",p.bandwidthMbps??0)}${num("trafficGiB","月流量（GiB）· 0 不限",p.trafficGiB??0,0,1000000000)}
      ${num("durationDays","有效期（天）",p.durationDays??30,1,3650)}${num("graceDays","到期保留（天）",p.graceDays??3,0,365)}
    </div>` : `
    <h3>${icon("gauge")}客户总额度 <small>0 表示仅受项目限制</small></h3><div class="grid">
      ${num("cpu","CPU（核）",(q.cpuMilli||0)/1000,0,1000000,0.001)}${num("memoryMiB","内存（MiB）",q.memoryMiB??0,0,1000000000)}
      ${num("diskGiB","磁盘总额度（GiB）",q.ephemeralDiskGiB??0)}${num("environments","环境数",q.environments??0)}
    </div>`;
  form((id?"编辑":"新增")+title,`${idField(product?"productId":"userId",title+" ID",id)}
    <label>${title}名称<input name="name" value="${esc(p.name)}" required maxlength="64"></label>
    ${enabled(product?"上架销售":"启用客户",p.enabled)}${specFields}`,"保存",data=>{
      const body=Object.fromEntries(data);
      body.enabled=data.has("enabled");
      const n=k=>Number(data.get(k));
      if(product){
        for (const k of ["cpu","memoryMiB","diskGiB","volumeGiB","uploadMbps","downloadMbps","portCount","bandwidthMbps","trafficGiB","durationDays","graceDays"]) body[k]=n(k);
      }else{
        body.quota={cpuMilli:Math.round(n("cpu")*1000),memoryMiB:n("memoryMiB"),ephemeralDiskGiB:n("diskGiB"),environments:n("environments")};
        for (const k of ["cpu","memoryMiB","diskGiB","environments"]) delete body[k];
      }
      return [`/admin/${view}${id?"/"+encodeURIComponent(id):""}`,id?"PUT":"POST",body];
    });
}

async function provision(view,id){
  const [products,customers]=await Promise.all([request(`${project()}/products`),request("/admin/customers")]);
  if (state.view!==view) return;
  const people=customers.items.filter(c=>c.enabled);
  if(!people.length) throw new Error("请先添加一个已启用的客户");
  if(!products.items.length) throw new Error("请先上架一个套餐");
  if(id&&view==="products"&&!products.items.some(p=>p.productId===id))throw new Error("该套餐已失效，请刷新后重新选择");
  if(id&&view==="customers"&&!people.some(c=>c.userId===id))throw new Error("该客户已停用，请刷新后重新选择");
  form("快速开通",`${idField("orderId","业务订单号","")}
    <label>客户<select name="userId" required>${people.map(c=>option(c.userId,`${c.name} · ${c.userId}`,view==="customers"&&c.userId===id)).join("")}</select></label>
    <label>套餐<select name="productId" required>${products.items.map(p=>option(p.productId,`${p.name} · ${spec(p)} · ${p.durationDays} 天`,view==="products"&&p.productId===id)).join("")}</select></label>
    <label>环境名称<input name="name" maxlength="63" placeholder="自动生成" pattern="[a-z0-9](?:[a-z0-9\\-]{0,61}[a-z0-9])?"></label>
    <details><summary>调度偏好</summary>
      <label>区域<input name="region" maxlength="128" placeholder="不指定"></label>
      <label>节点 ID<input name="nodeId" maxlength="128" placeholder="自动调度"></label>
    </details>`,"确认开通",data=>[`${project()}/orders`,"POST",Object.fromEntries(data)]);
  $("#command").elements.orderId.value="ord-"+uid().slice(0,12);
}

function batchRenew(){
  const options=records.filter(o=>o.suspension!=="CLOSED" && Date.parse(o.purgeAt)>Date.now());
  if(!options.length)throw new Error("本页没有可续费的订单");
  form("批量续费",`${num("days","续费天数",30,1,3650)}<h3>本页可续费订单</h3>
    ${options.map(o=>`<label class="check"><input type="checkbox" name="order" value="${esc(o.orderId)}">${esc(o.orderId)} · ${esc(o.userId)} · ${time(o.expiresAt)}</label>`).join("")}`,
    "确认续费",data=>{
      const orderIds=data.getAll("order");
      if(!orderIds.length)throw new Error("至少选择一笔订单");
      return [`${project()}/orders/batch-renew`,"POST",{orderIds,days:Number(data.get("days"))}];
    });
}

async function adjustOrder(o){
  const catalog=await request(`${project()}/products`);
  if(state.view!=="orders")return;
  const compatible=catalog.items.filter(p=>p.productId!==o.product.productId &&
    ["templateId","portCount","diskGiB","volumeGiB","uploadMbps","downloadMbps"].every(key=>p[key]===o.product[key]));
  const plans=compatible.length&&!o.suspension&&!o.pendingProduct&&["RUNNING","STOPPED"].includes(o.phase);
  const choices=[
    o.frozen?["unfreeze","解冻订单"]:["freeze","冻结订单"],
    ...(o.product.trafficGiB?[["add-traffic","增加本月流量包"]]:[]),
    ["reset-traffic","重置本月用量"],
    ...(plans?[["change-plan","升级 / 降级套餐"]]:[])
  ];
  form("调整订单",`<strong>${esc(o.orderId)} · ${esc(o.product.name)}</strong><p>本月流量：${traffic(o)}</p>
    <label>调整类型<select name="action">${choices.map(([key,label])=>option(key,label,false)).join("")}</select></label>
    <div id="biz-extra"></div>`,"确认调整",data=>{
      const body=Object.fromEntries(data);
      if(body.gib)body.gib=Number(body.gib);
      return [`${project()}/orders/${encodeURIComponent(o.orderId)}/adjust`,"POST",body];
    });
  const action=$("#command").elements.action;
  action.onchange=()=>$("#biz-extra").innerHTML={
    freeze:"<p>系统将暂停该环境。冻结不延长到期时间。</p>",
    unfreeze:"<p>解除冻结后仍受到期、客户和流量限制。</p>",
    "add-traffic":`<p>流量包于下个 UTC 自然月失效。</p>${num("gib","流量包（GiB）",10,1,1000000000)}`,
    "reset-traffic":"<p>本月已用流量归零。原始计量数据和已购买流量包保留。</p>",
    "change-plan":`<p>不改变当前到期时间。节点确认后新套餐生效。</p><label>新套餐<select name="productId" required>
      ${compatible.map(p=>option(p.productId,`${p.name} · ${spec(p)}`,false)).join("")}</select></label>`
  }[action.value];
  action.onchange();
}

async function partnerList(){
  const result=await request("/admin/partners");
  if(state.view!=="customers")return;
  partners=result.items;
  openDialog("代理商",partners.length?`<ul class="events">${partners.map(p=>`<li><div>
    ${link("biz-partner-edit",p.projectId,p.name)}<small>${esc(p.projectId)} · ${p.quota.environments} 个环境</small>
    </div><div class="spacer"></div>${active(p.enabled,"启用","暂停")}
    ${tool("biz-partner-edit","sliders-horizontal","修改代理额度",p.projectId)}
    ${tool("biz-partner-rotate","key-round","重置代理凭据",p.projectId)}</li>`).join("")}</ul>`:empty("暂无代理商"),
    `<button class="primary" data-action="biz-partner-new">${icon("plus")}新增代理商</button>`);
}

function partnerReceipt(result){
  window.dispatchEvent(new Event("admin-change"));
  if(!result.secret){toast("代理商已更新");return}
  openDialog("代理商凭据",`<dl>${pair("项目 ID",copy(result.projectId))}${pair("客户端 ID",copy(result.clientId))}
    ${pair("客户端密钥",copy(result.secret))}</dl><p>密钥仅显示一次，请通过安全渠道交付。</p>`);
  const body=$(".dialog-body",dialog);
  dialog.addEventListener("close",()=>body.replaceChildren(),{once:true});
}

function editPartner(p){
  const q=p?.quota||{};
  form(p?"编辑代理商":"新增代理商",`${idField("projectId","项目 ID",p?.projectId)}
    <label>代理商名称<input name="name" value="${esc(p?.name)}" required maxlength="64"></label>
    ${enabled("启用项目",p?.enabled)}
    ${p?"":`<label class="check"><input type="checkbox" name="copyCatalog" checked>复制主项目生效模板与上架套餐</label>`}
    <h3>项目配额</h3><div class="grid">
    ${num("cpu","CPU（核）",(q.cpuMilli??4000)/1000,0,1000000,0.001)}${num("memory","内存（MiB）",q.memoryMiB??8192,0,1000000000)}
    ${num("disk","磁盘总额度（GiB）",q.ephemeralDiskGiB??100)}${num("count","环境数",q.environments??10)}</div>`,
    "保存",data=>{
      const n=k=>Number(data.get(k));
      const body={name:data.get("name"),projectId:data.get("projectId"),enabled:data.has("enabled"),copyCatalog:data.has("copyCatalog"),
        quota:{cpuMilli:Math.round(n("cpu")*1000),memoryMiB:n("memory"),ephemeralDiskGiB:n("disk"),environments:n("count")}};
      return ["/admin/partners"+(p?"/"+encodeURIComponent(p.projectId):""),p?"PUT":"POST",body];
    },false,partnerReceipt);
}

async function usage(id){
  const result=await showLoading(`/environments/${encodeURIComponent(id)}/usage?limit=24`,"小时用量");
  if(!result)return;
  const mb=v=>(v/1048576).toFixed(1);
  openDialog("小时用量",result.items.length?`<ul class="events">${result.items.map(h=>`<li><div><strong>${time(h.hour)}</strong>
    <small>CPU ${h.cpuPercent.toFixed(1)}% · 内存 ${mb(h.memoryBytes)} MiB · 磁盘 ${h.diskBytes==null?"未采样":mb(h.diskBytes)+" MiB"}</small>
    <small>入站 ${mb(h.rxBytes)} MiB · 出站 ${mb(h.txBytes)} MiB · ${h.samples} 次采样</small></div></li>`).join("")}</ul>`:empty("暂无用量数据"));
}

export async function commerceAction(name,value){
  const view=state.view;
  if(name==="biz-usage")return usage(value);
  if(name!=="biz-related" && !Object.hasOwn(titles,view)) return;
  const item=name==="biz-related"?await showLoading(`${project()}/orders/${encodeURIComponent(value)}`,"关联订单"):
    records.find(x=>(x.orderId||x.productId||x.userId)===value);
  switch(name){
    case "biz-next": case "biz-prev":
      if(view==="orders"){
        if(name==="biz-next"&&next)cursors.push(next);
        if(name==="biz-prev"&&cursors.length>1)cursors.pop();
        page=cursors.length;
        return showCommercePage();
      }
      page+=name==="biz-next"?1:-1;
      $("#biz-rows").innerHTML=table(view,records);
      return;
    case "biz-batch":return batchRenew();
    case "biz-adjust":return adjustOrder(item);
    case "biz-partners":return partnerList();
    case "biz-partner-new":return editPartner();
    case "biz-partner-edit":return editPartner(partners.find(p=>p.projectId===value));
    case "biz-partner-rotate":return form("重置代理凭据",`<strong>${esc(value)}</strong><p>旧客户端及其令牌会立即失效。</p>`,"确认重置",
      ()=>[`/admin/partners/${encodeURIComponent(value)}/rotate`,"POST",{}],true,partnerReceipt);
    case "biz-new":return view==="orders"?provision(view):editCatalog(view);
    case "biz-order":return provision(view,value);
    case "biz-edit":return editCatalog(view,item);
    case "biz-delete":
      return form("删除"+titles[view],`<strong>${esc(item.name)}</strong>
        <p>${view==="products"?"已开通的订单将保留原规格。":"仍有环境的客户无法删除。"}删除后此 ID 将保留，不可重新使用。</p>`,
        "确认删除",()=>[`/admin/${view}/${encodeURIComponent(value)}`,"DELETE"],true);
    case "biz-sso":{
      const result=await request(`${project()}/sso`,{method:"POST",body:{userId:value}});
      if(state.view!==view)return;
      openDialog("一次性登录链接",`<dl>${pair("客户",esc(item.name))}${pair("有效期至",time(result.expiresAt))}
        ${pair("登录链接",copy(result.url))}</dl><p>此链接可直接访问该客户的环境。仅发给本人，使用后立即失效。</p>`);
      const content=$(".dialog-body",dialog);
      dialog.addEventListener("close",()=>content.replaceChildren(),{once:true});
      return;
    }
    case "biz-renew":{
      form("续费",`<strong>${esc(value)} · ${esc(item.product.name)}</strong><p>当前到期：${time(item.expiresAt)}</p>
        ${num("days","续费天数",item.product.durationDays,1,3650)}<small id="expiry"></small>`,"确认续费",
        data=>[`${project()}/orders/${encodeURIComponent(value)}/renew`,"POST",{days:Number(data.get("days"))}]);
      const days=$("#command").elements.days;
      days.oninput=()=>{
        const start=Math.max(Date.now(),Date.parse(item.expiresAt));
        $("#expiry").textContent=days.validity.valid?`预计续费至 ${time(start+Number(days.value)*86400000)}`:"";
      };
      days.oninput();
      return;
    }
    case "biz-related": case "biz-detail":{
      if (!item) return;
      const o=item,p=o.product;
      return openDialog("订单详情",`<dl>${pair("订单号",copy(o.orderId))}${pair("客户 ID",esc(o.userId))}
        ${pair("环境",link("detail",o.environmentId,o.name))}${pair("环境状态",badge(o.phase))}
        ${pair("订单状态",o.suspension?status(o):"有效")}${pair("套餐快照",esc(p.name)+" · "+esc(p.productId))}
        ${o.pendingProduct?pair("待生效套餐",esc(o.pendingProduct.name)):""}
        ${pair("资源规格",spec(p))}${pair("模板 / 端口数",`${esc(p.templateId)} / ${p.portCount||"随模板"}`)}
        ${pair("上行 / 下行限速", [p.uploadMbps,p.downloadMbps].map(v=>v?`${v} Mbps`:"不限").join(" / "))}
        ${pair("合同带宽",p.bandwidthMbps?p.bandwidthMbps+" Mbps":"未约定")}${pair("本月流量",traffic(o))}
        ${pair("流量包",`${o.extraGiB} GiB`)}${pair("资源计量",link("biz-usage",o.environmentId,"小时用量"))}
        ${pair("创建时间",time(o.createdAt))}${pair("到期时间",time(o.expiresAt))}${pair("回收时间",time(o.purgeAt))}</dl>`);
    }
  }
}
