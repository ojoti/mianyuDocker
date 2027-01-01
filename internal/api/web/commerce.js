import { $, badge, copy, empty, esc, icon, memory, option, pair, projectPath, request, state, time, toast, tool, uid } from "./core.js";
import { openDialog } from "./forms.js";
import { showLoading } from "./details.js";

const project = () => projectPath(state.overview.projectId);
const titles = {products:"套餐", customers:"客户", orders:"订单"};
const reasons = {TRAFFIC:"月流量已用完", EXPIRED:"已到期", DISABLED:"已禁用", CLOSED:"已关闭"};
const active = (enabled, on, off) => `<span class="badge ${enabled?"green":"gray"}"><i></i>${enabled?on:off}</span>`;
const link = (action,id,text) => `<button type="button" class="link" data-action="${action}" data-value="${esc(id)}">${esc(text)}</button>`;
const spec = p => `${p.cpu} 核 / ${memory(p.memoryMiB)} / ${p.diskGiB} GiB`;
const traffic = o => `${((o.rxBytes+o.txBytes)/1073741824).toFixed(2)} GiB / ${o.product.trafficGiB?o.product.trafficGiB+" GiB":"不限"}`;
const status = o => o.suspension ? active(false,"",reasons[o.suspension]||"已暂停") : badge(o.phase);
const dialog = $("#dialog");
let page = 1, query = "", previous = "", generation = 0, records = [];

function table(view, data) {
  const headers = {
    products:["套餐名称","状态","CPU / 内存 / 磁盘","有效期 / 保留期","操作"],
    customers:["客户名称","状态","CPU / 内存上限","环境 / 磁盘上限","操作"],
    orders:["订单 / 客户","状态","套餐 / 本月流量","到期时间","操作"]
  }[view];
  const q = query.trim().toLowerCase();
  const visible = data.filter(item => [item.name,item.productId,item.userId,item.orderId,item.product?.name,item.templateId]
    .some(value=>value?.toLowerCase().includes(q)));
  if (!visible.length) return empty(q?"没有匹配的记录":`暂无${titles[view]}`);
  const count = Math.ceil(visible.length/10);
  page = Math.max(1,Math.min(count,page));
  const rows = visible.slice((page-1)*10,page*10).map(item=>{
    if (view==="orders") {
      const o = item;
      const renew = o.suspension!=="CLOSED" && Date.parse(o.purgeAt)>Date.now();
      return [`${link("biz-detail",o.orderId,o.orderId)}<small>${esc(o.userId)}</small>`, status(o),
        `${esc(o.product.name)}<small>${traffic(o)}</small>`, `<time>${time(o.expiresAt)}</time>`,
        `<div class="tools">${tool("biz-detail","file-text","订单详情",o.orderId)}
        ${tool("detail","box","环境详情",o.environmentId)}${renew?tool("biz-renew","timer","续费",o.orderId):""}</div>`];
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
    <div class="pager">共 ${visible.length} 条<div class="spacer"></div>${arrow("prev","上一页","chevron-left",page===1)}
    第 ${page} 页 ${arrow("next","下一页","chevron-right",page===count)}</div>`;
}

async function allOrders() {
  let cursor = "";
  const items = [];
  do {
    const result = await request(`${project()}/orders?limit=200&cursor=${encodeURIComponent(cursor)}`);
    items.push(...result.items);
    cursor=result.nextCursor;
  } while (cursor);
  return items.sort((a,b)=>Date.parse(b.createdAt)-Date.parse(a.createdAt));
}

export async function showCommercePage(background=false){
  const view = state.view, version = ++generation, key = `${state.session}:${view}`;
  if (!Object.hasOwn(titles,view)) return;
  if (previous!==key) {previous=key;query="";page=1}
  const data = view==="orders" ? await allOrders() : (await request("/admin/"+view)).items;
  if (view!==state.view||version!==generation) return;
  if (background && (dialog.open || document.activeElement?.id==="biz-search")) return;
  records=data;
  const focused=document.activeElement?.id==="biz-search", pos=focused?document.activeElement.selectionStart:0;
  if (background && $("#biz-rows")) {
    $("#biz-rows").innerHTML=table(view,records);
  } else $("#content").innerHTML=`<section><div class="toolbar">
    <label class="field search">${icon("search")}<input type="search" id="biz-search" aria-label="搜索${titles[view]}"
    placeholder="搜索" value="${esc(query)}"></label><div class="spacer"></div>
    <button class="primary" data-action="biz-new">${icon("plus")}${view==="orders"?"快速开通":"新增"+titles[view]}</button></div>
    <div id="biz-rows">${table(view,data)}</div></section>`;
  if(view==="orders"){
    const busy=data.some(o=>!["RUNNING","STOPPED","DELETED","FAILED"].includes(o.phase));
    $("#biz-rows").dataset.busy=busy?"1":"0";
  }
  const search=$("#biz-search");
  search.oninput=()=>{query=search.value;page=1;$("#biz-rows").innerHTML=table(view,records)};
  if (focused) {search.focus();search.setSelectionRange(pos,pos)}
}

function form(title,contents,confirm,prepare,danger=false) {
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
      dialog.close();
      toast(result?.operationId?"开通任务已提交":result?.expiresAt?`已续费至 ${time(result.expiresAt)}`:"已保存");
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
      ${num("bandwidthMbps","合同带宽（Mbps）",p.bandwidthMbps??0)}${num("trafficGiB","月流量（GiB）· 0 不限",p.trafficGiB??0,0,1000000000)}
      ${num("durationDays","有效期（天）",p.durationDays??30,1,3650)}${num("graceDays","到期保留（天）",p.graceDays??3,0,365)}
    </div>` : `
    <h3>${icon("gauge")}客户总额度 <small>0 表示仅受项目限制</small></h3><div class="grid">
      ${num("cpu","CPU（核）",(q.cpuMilli||0)/1000,0,1000000,0.001)}${num("memoryMiB","内存（MiB）",q.memoryMiB??0,0,1000000000)}
      ${num("diskGiB","临时磁盘（GiB）",q.ephemeralDiskGiB??0)}${num("environments","环境数",q.environments??0)}
    </div>`;
  form((id?"编辑":"新增")+title,`${idField(product?"productId":"userId",title+" ID",id)}
    <label>${title}名称<input name="name" value="${esc(p.name)}" required maxlength="64"></label>
    ${enabled(product?"上架销售":"启用客户",p.enabled)}${specFields}`,"保存",data=>{
      const body=Object.fromEntries(data);
      body.enabled=data.has("enabled");
      const n=k=>Number(data.get(k));
      if(product){
        for (const k of ["cpu","memoryMiB","diskGiB","portCount","bandwidthMbps","trafficGiB","durationDays","graceDays"]) body[k]=n(k);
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

export async function commerceAction(name,value){
  const view=state.view;
  if(name!=="biz-related" && !Object.hasOwn(titles,view)) return;
  const item=name==="biz-related"?await showLoading(`${project()}/orders/${encodeURIComponent(value)}`,"关联订单"):
    records.find(x=>(x.orderId||x.productId||x.userId)===value);
  switch(name){
    case "biz-next": case "biz-prev":
      page+=name==="biz-next"?1:-1;
      $("#biz-rows").innerHTML=table(view,records);
      return;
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
        ${pair("资源规格",spec(p))}${pair("模板 / 端口数",`${esc(p.templateId)} / ${p.portCount||"随模板"}`)}
        ${pair("合同带宽",p.bandwidthMbps?p.bandwidthMbps+" Mbps":"未约定")}${pair("本月流量",traffic(o))}
        ${pair("创建时间",time(o.createdAt))}${pair("到期时间",time(o.expiresAt))}${pair("回收时间",time(o.purgeAt))}</dl>`);
    }
  }
}
