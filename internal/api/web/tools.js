import { $, badge, empty, envPath, esc, icon, option, request, state, time, tool, uid } from "./core.js";
import { openDialog } from "./forms.js";

const sizes = ["B", "KiB", "MiB", "GiB", "TiB"];
function bytes(n) {
  let unit = 0;
  while (n >= 1024 && unit < sizes.length - 1) { n /= 1024; unit++; }
  return `${unit ? n.toFixed(1) : n} ${sizes[unit]}`;
}
const fileLimit = 2 * 1024 * 1024;
const errors = {
  TERMINAL_DISABLED:"此节点未启用终端",
  TOOL_STALE:"环境配置或状态已改变，请重新打开工具",
  TOOL_TIMEOUT:"任务超时，执行结果未知，请核对后再操作",
  IMAGE_PULL_FAILED:"镜像拉取失败，请检查仓库配置",
  CAPABILITY_UNSUPPORTED:"当前节点不支持此操作"
};
const wait = ms => new Promise(resolve => setTimeout(resolve,ms));
export async function job(body, current) {
  const session = state.session;
  const {id} = await request("/admin/tools",{method:"POST",body,key:uid()});
  const start = Date.now();
  while (Date.now()-start < 13*60*1000) {
    await wait(Date.now()-start < 8000 ? 800 : 2400);
    if (!current() || session !== state.session) return null;
    const status = await request(`/admin/tools/${encodeURIComponent(id)}`);
    if (!current()) return null;
    if (status.status === "FAILED") throw new Error(errors[status.errorCode] || "节点执行失败，请检查环境权限与节点配置");
    if (status.resultExpired) throw new Error("任务结果已过期");
    if (status.status === "SUCCEEDED") return status.result;
  }
  throw new Error("等待超时，请先确认执行结果");
}

let selectedNode = "";
const imageCache = new Map();
function clearImages(){imageCache.clear();selectedNode=""}
window.addEventListener("signed-out",clearImages);
window.addEventListener("switch-project",clearImages);
function imageTable(panel,list) {
  const term = $("#image-filter",panel).value.toLowerCase();
  const entries = list.filter(v => [v.ref,v.id].some(s=>s.toLowerCase().includes(term)));
  $("#image-list",panel).innerHTML = !entries.length ? empty(term ? "没有匹配的镜像" : "节点暂无带标签的镜像") :
    `<table><thead><tr><th>镜像</th><th>大小</th><th>构建时间</th><th>操作</th></tr></thead><tbody>
    ${entries.map(img=>`<tr><td data-label="镜像"><span>${esc(img.ref)}</span><small title="${esc(img.id)}">${esc(img.id.slice(0,19))}</small></td>
    <td data-label="大小">${bytes(img.size)}</td><td data-label="构建时间"><time>${time(img.created*1000)}</time></td>
    <td data-label="操作"><div class="tools">${tool("tool-update-image","refresh-cw","更新镜像",img.ref)}
    ${tool("tool-remove-image","trash-2","移除镜像",img.ref,"danger-text")}</div></td></tr>`).join("")}</tbody></table>`;
}

async function loadImages(panel,kind="IMAGE_LIST",image="") {
  const controls = $("fieldset",panel);
  if (controls.disabled) return;
  const nodeId = $("#image-node",panel).value;
  const status = $(".tool-status",panel);
  const current = () => panel.isConnected && state.view === "images";
  const cacheKey = `${state.session}:${nodeId}`;
  controls.disabled = true;
  try {
    status.textContent = kind === "IMAGE_LIST" ? "正在读取镜像…" : "正在执行镜像任务…";
    if (kind !== "IMAGE_LIST") {
      imageCache.delete(cacheKey);
      if (!await job({kind,nodeId,image},current)) return;
      $("#image-name",panel).value = "";
      status.textContent = "正在刷新镜像…";
    }
    const result = await job({kind:"IMAGE_LIST",nodeId},current);
    if (!result) return;
    const list = result.images || [];
    imageCache.set(cacheKey,{list,at:Date.now()});
    imageTable(panel,list);
    status.textContent = `共 ${list.length} 个镜像标签`;
  } catch (e) {
    status.textContent = e.message;
  } finally { controls.disabled = false; }
}

export async function showToolsPage() {
  const content = $("#content");
  if ($("#image-tools fieldset:disabled",content)) return;
  content.innerHTML = '<section id="image-tools"><div class="tool-status" role="status">正在读取节点…</div></section>';
  const panel = $("#image-tools");
  const info = await request("/admin/nodes");
  if (!panel.isConnected || state.view !== "images") return;
  const online = info.items.filter(n=>n.enabled && ["READY","DRAINING"].includes(n.status));
  if (!online.length) { panel.innerHTML=empty("暂无在线节点"); return; }
  if (!online.some(n=>n.id===selectedNode)) selectedNode = online[0].id;
  panel.innerHTML = `<fieldset class="tool-fields"><div class="toolbar">
    <select id="image-node" aria-label="节点">${online.map(n=>option(n.id,n.name || n.id,n.id===selectedNode)).join("")}</select>
    <label class="field search">${icon("search")}<input id="image-filter" type="search" placeholder="搜索镜像" aria-label="搜索镜像"></label>
    ${tool("tool-reload-images","refresh-cw","刷新镜像")}</div>
    <form id="image-pull" class="tool-line"><input id="image-name" required maxlength="512" aria-label="镜像名称" placeholder="仓库 / 镜像:标签">
    <button class="primary" type="submit">${icon("download")}拉取镜像</button></form>
    <div id="image-list"></div></fieldset><div class="tool-status" role="status"></div>`;
  $("#image-node",panel).onchange = event => {
    selectedNode = event.target.value;
    $("#image-list",panel).replaceChildren();
    loadImages(panel);
  };
  $("#image-filter",panel).oninput = () => imageTable(panel,imageCache.get(`${state.session}:${selectedNode}`)?.list || []);
  $("#image-pull",panel).onsubmit = event => {
    event.preventDefault();
    const image = $("#image-name",panel).value.trim();
    if (image) loadImages(panel,"IMAGE_PULL",image);
  };
  const cached = imageCache.get(`${state.session}:${selectedNode}`);
  if (cached && Date.now()-cached.at<60000) {
    imageTable(panel,cached.list);
    $(".tool-status",panel).textContent = `共 ${cached.list.length} 个镜像标签`;
  } else await loadImages(panel);
}

export function toolButtons(env) {
  if (!env.status.nodeId || !["RUNNING","STOPPED"].includes(env.status.phase)) return "";
  if (env.status.phase==="STOPPED" && !env.spec.volumePath) return "";
  return tool("tool-open","folder-kanban","环境工具",env.id);
}

const active = panel => panel?.isConnected && $("#dialog").open;
const envURL = env => `/admin/environments/${encodeURIComponent(env.id)}`;
function openPanel(env,tab) {
  const tabs = [];
  if (env.status.phase==="RUNNING") tabs.push(["files","文件","folder"],["terminal","终端","terminal"],["pty","交互终端","square-terminal"]);
  if (env.spec.volumePath) tabs.push(["backups","备份","database"]);
  if (!tabs.length) throw new Error("当前状态无法使用环境工具");
  if (!tabs.some(([name])=>name===tab)) tab = tabs[0][0];
  openDialog(`环境工具 · ${env.name}`,`<div class="tabs">${tabs.map(([name,title,glyph])=>
    `<button data-action="tool-tab" data-value="${name}" aria-pressed="${tab===name}">${icon(glyph)}${title}</button>`).join("")}</div>
    <div id="environment-tools" data-env="${esc(env.id)}"><fieldset class="tool-fields"></fieldset>
    <div class="tool-status" role="status"></div></div>`);
  const panel = $("#environment-tools");
  if (tab==="terminal") terminal(panel,env);
  else if(tab==="pty") return interactive(panel,env);
  else return busy(panel,()=>tab==="files" ? files(panel,env,"") : backups(panel,env));
}

async function busy(panel,work) {
  const controls = $("fieldset",panel);
  if (controls.disabled) return;
  const status = $(".tool-status",panel);
  status.textContent = "正在处理…";
  const tabs = panel.previousElementSibling.querySelectorAll("button");
  tabs.forEach(button=>button.disabled=true);
  controls.disabled = true;
  try {
    const message = await work();
    if (active(panel)) status.textContent = message || "";
  } catch (e) { status.textContent = e.message; }
  finally {
    controls.disabled=false;
    tabs.forEach(button=>button.disabled=false);
  }
}
const run = (panel,kind,extra={}) => job({kind,environmentId:panel.dataset.env,...extra},()=>active(panel));

function terminal(panel,env) {
  $("fieldset",panel).innerHTML = `<small>${esc(env.spec.runAs || "101:101")} · ${esc(env.spec.volumePath || "/tmp")}</small>
    <pre aria-live="polite"></pre><form class="tool-line"><input required maxlength="4096" aria-label="命令" autocomplete="off" spellcheck="false">
    <button type="submit" class="primary">${icon("play")}执行</button></form>`;
  $("form",panel).onsubmit = event=>{
    event.preventDefault();
    const input = $("input",panel);
    const command = input.value;
    if (!command.trim()) return;
    busy(panel,async()=>{
      input.value="";
      const result = await run(panel,"TERMINAL",{command});
      if (!result) return;
      $("pre",panel).textContent=result.output || "";
      return `退出码 ${result.exitCode || 0}`;
    });
  };
}

function encode(data) {
  if (data.length>fileLimit) throw new Error("单个文件不能超过 2 MiB");
  let binary = "";
  for (let i=0;i<data.length;i+=16384) binary += String.fromCharCode(...data.subarray(i,i+16384));
  return btoa(binary);
}

function script(name) {
  return new Promise((resolve,reject)=>{
    const el=document.createElement("script");
    el.src="/assets/"+name;
    el.onload=resolve;
    el.onerror=()=>reject(new Error("静态资源无法载入"));
    document.head.append(el);
  });
}

async function interactive(panel,env) {
  const area=$("fieldset",panel),status=$(".tool-status",panel);
  area.innerHTML=`<div class="terminal-screen"></div><div class="tool-line">
    <small>${esc(env.spec.runAs||"101:101")} · ${esc(env.spec.volumePath||"/tmp")}</small>
    <div class="spacer"></div><button id="tty-close">${icon("square")}断开连接</button></div>`;
  status.textContent="正在连接…";
  let term,observer,path,ended=false;
  const session=state.session;
  const live=()=>active(panel)&&state.session===session&&!ended;
  try {
    if(!window.Terminal) await script("xterm.js");
    if(!window.FitAddon) await script("addon-fit.js");
    if(!live())return;
    const screen=$(".terminal-screen",panel);
    term=new window.Terminal({fontSize:14,scrollback:1000,cursorBlink:true,theme:{background:"#101820"},allowProposedApi:false});
    const fit=new window.FitAddon.FitAddon();
    term.loadAddon(fit);
    term.open(screen);
    fit.fit();
    term.focus();
    const {id}=await request("/admin/tools",{method:"POST",body:{kind:"PTY",environmentId:env.id},key:uid()});
    path=`/admin/terminal/${encodeURIComponent(id)}`;
    const size=()=>({cols:Math.max(10,Math.min(term.cols,400)),rows:Math.max(2,Math.min(term.rows,160))});
    let resize=size(),buffer="",ticks=0;
    $("#tty-close",panel).onclick=()=>{ended=true};
    term.onData(data=>{if(buffer.length+data.length<32768)buffer+=data;else status.textContent="输入过长，请分段粘贴"});
    term.onResize(()=>{resize=size()});
    observer=new ResizeObserver(()=>{if(live())fit.fit()});
    observer.observe(screen);
    while(live()){
      const body={...resize};
      resize=null;
      if(buffer){
        body.data=encode(new TextEncoder().encode(buffer.slice(0,4096)));
        buffer=buffer.slice(4096);
      }
      const frame=await request(path,{method:"POST",body});
      if(!live())break;
      if(frame.data) {
        term.write(Uint8Array.from(atob(frame.data),c=>c.charCodeAt(0)));
        status.textContent="已连接";
      }
      if(frame.close){
        const result=await request(`/admin/tools/${id}`);
        if(result.status==="FAILED")throw new Error(errors[result.errorCode]||"节点无法建立终端");
        break;
      }
      if(++ticks>20000)break;
      await wait(frame.data?12:100);
    }
    status.textContent="连接已关闭";
  } catch(e) {status.textContent=e.message}
  finally{
    ended=true;
    observer?.disconnect();
    term?.dispose();
    if(path && session===state.session)request(path,{method:"POST",body:{close:true}}).catch(()=>{});
    if(active(panel))area.innerHTML=`<button data-action="tool-tab" data-value="pty">${icon("refresh-cw")}重新连接</button>`;
  }
}

async function files(panel,env,dir) {
  const result = await run(panel,"FILES",{path:dir});
  if (!result) return;
  panel.dataset.dir=dir;
  const list=(result.files || []).sort((a,b)=>Number(b.dir)-Number(a.dir) || a.name.localeCompare(b.name));
  const entries=list.map(file=>{
    const path = dir ? `${dir}/${file.name}` : file.name;
    return `<div class="tool-row">
      <button class="link" data-action="${file.dir?"tool-dir":"tool-edit"}" data-value="${esc(path)}">
      ${icon(file.dir?"folder":"file-text")}${esc(file.name)}</button>
      <small>${file.dir?"目录":bytes(file.size)}</small>
      <button class="link" data-action="tool-mode" data-mode="${esc(file.mode)}" data-value="${esc(path)}" title="修改权限">${esc(file.mode)}</button>
      ${file.dir?"":tool("tool-download","download","下载",path)}</div>`;
  });
  $("fieldset",panel).innerHTML = `<div class="tool-line">${dir ? tool("tool-dir","arrow-left","上一级",dir.split("/").slice(0,-1).join("/")) : ""}
    <strong>${esc(env.spec.volumePath || "/tmp")}/${esc(dir)}</strong>
    <div class="spacer"></div>${tool("tool-dir","refresh-cw","刷新",dir)}</div>
    <div class="tool-line"><button data-action="tool-new">${icon("plus")}新建文件</button>
    <button data-action="tool-upload">上传</button><button data-action="tool-unzip">解压 ZIP</button>${tool("tool-zip","download","打包下载当前目录",dir)}
    <input type="file" hidden aria-label="选择文件"></div>
    ${entries.join("") || "<small>空目录</small>"}`;
  return `${entries.length} 项`;
}

async function editor(panel,env,path,text) {
  const dir = panel.dataset.dir;
  const initial = path || (dir ? dir+"/" : "");
  $("fieldset",panel).innerHTML=`<form>
    <label>文件路径<input required maxlength="512" value="${esc(initial)}" ${path?"readonly":""}></label>
    <div class="code-editor"><pre class="hljs" aria-hidden="true"></pre><textarea aria-label="文本内容" wrap="off" spellcheck="false"></textarea></div><div class="tool-line">
    <button type="button" data-action="tool-dir" data-value="${esc(dir)}">返回</button>
    <div class="spacer"></div><button class="primary" type="submit">${icon("check")}保存</button></div></form>`;
  const input=$("textarea",panel),preview=$(".hljs",panel);
  input.value=text;
  const update=()=>{
    const ext=$("input",panel).value.split(".").at(-1).toLowerCase();
    const paint=window.hljs && input.value.length<64000 && window.hljs.getLanguage(ext);
    input.classList.toggle("colored",!!paint);
    if(paint) preview.innerHTML=window.hljs.highlight(input.value,{language:ext,ignoreIllegals:true}).value+"\n";
    else preview.textContent="";
    preview.scrollTo(input.scrollLeft,input.scrollTop);
  };
  input.oninput=$("input",panel).oninput=update;
  input.onscroll=()=>preview.scrollTo(input.scrollLeft,input.scrollTop);
  $("form",panel).onsubmit=event=>{
    event.preventDefault();
    const target=$("input",panel).value;
    if (!path && !confirm(`创建 ${target}？同名文件将被覆盖。`)) return;
    busy(panel,async()=>{
      const data=encode(new TextEncoder().encode($("textarea",panel).value));
      if (await run(panel,"WRITE",{path:target,data})) return files(panel,env,dir);
    });
  };
  if(!window.hljs)await script("highlight.min.js").catch(()=>{});
  if(input.isConnected)update();
}

function upload(panel,env,unzip) {
  const input=$('input[type="file"]',panel);
  input.value="";
  input.accept=unzip?".zip":"";
  input.onchange=()=>{
    const selected=input.files[0];
    if (!selected || !confirm(`${unzip?"解压":"上传"} ${selected.name}？同名文件将被覆盖。`)) return;
    busy(panel,async()=>{
      if (selected.size>fileLimit) throw new Error("单个文件不能超过 2 MiB");
      const data=encode(new Uint8Array(await selected.arrayBuffer()));
      if (!active(panel)) return;
      const dir=panel.dataset.dir, path=unzip ? dir : (dir ? `${dir}/${selected.name}` : selected.name);
      if (await run(panel,unzip?"UNZIP":"WRITE",{path,data})) return files(panel,env,dir);
    });
  };
  input.click();
}

async function readFile(panel,env,path,download,zip=false) {
  const result=await run(panel,zip?"ZIP":"READ",{path});
  if (!result) return;
  const data=Uint8Array.from(atob(result.data || ""),c=>c.charCodeAt(0));
  if (download) {
    const a=document.createElement("a");
    a.href=URL.createObjectURL(new Blob([data],{type:"application/octet-stream"}));
    a.download=zip?(path.split("/").at(-1)||env.name)+".zip":path.split("/").at(-1);
    a.click();
    setTimeout(()=>URL.revokeObjectURL(a.href),30000);
    return;
  }
  let text;
  try {
    text=new TextDecoder("utf-8",{fatal:true}).decode(data);
    if (text.includes("\0")) throw new Error();
  } catch {throw new Error("不是可编辑的 UTF-8 文本，请下载文件");}
  return editor(panel,env,path,text);
}

async function backups(panel,env) {
  const {items,schedule,nextRun,lastStatus}=await request(`${envURL(env)}/backups`);
  if (!active(panel)) return;
  const lines=items.map(v=>`<div class="tool-line backup-item"><div>
    <strong>${time(v.createdAt)}</strong>
    <small>${v.scheduled?"计划":"手动"} · ${v.remote?"S3":"本地"} · ${bytes(v.size)}</small>
    <small title="${esc(v.id)} · SHA-256: ${esc(v.digest)}">${esc(v.id)}</small></div>
    ${env.status.phase==="STOPPED"?tool("tool-restore","rotate-ccw","恢复备份",v.id):""}
    ${tool("tool-drop","trash-2","删除备份",v.id,"danger-text")}</div>`);
  $("fieldset",panel).innerHTML=`<div class="tool-line">
    <strong>${esc(env.spec.volumePath)}</strong><div class="spacer"></div>
    ${tool("tool-tab","refresh-cw","刷新","backups")}</div>
    <form><div class="grid"><label>目标<select id="backup-destination">
    ${option("local","节点本地",!schedule.remote)}${option("remote","S3 对象存储",schedule.remote)}</select></label>
    <label>间隔（小时，0 停用）<input id="backup-hours" type="number" min="0" max="720" required value="${schedule.everyHours}"></label>
    <label>计划备份保留份数（0 不清理）<input id="keep-backups" type="number" min="0" max="99" required value="${schedule.keepLast||0}"></label></div>
    <div class="tool-line"><button type="submit">${icon("clock")}保存计划</button>
    <button type="button" class="primary" data-action="tool-backup" ${items.length>=100?"disabled":""}>${icon("database")}立即备份</button></div></form>
    <div class="tool-line"><small>${nextRun?`下次 ${time(nextRun)}`:"计划已停用"}</small>${lastStatus?badge(lastStatus,true):""}</div>
    ${env.status.phase==="RUNNING"?"<small>运行中备份可能不一致，恢复需先停止环境。</small>":""}
    ${lines.join("") || "<p>暂无备份</p>"}`;
  $("form",panel).onsubmit=event=>{
    event.preventDefault();
    busy(panel,async()=>{
      const body={everyHours:Number($("#backup-hours",panel).value),remote:$("#backup-destination",panel).value==="remote",keepLast:Number($("#keep-backups",panel).value)};
      if(body.everyHours&&body.keepLast&&(!schedule.keepLast||body.keepLast<schedule.keepLast||schedule.remote!==body.remote)
        &&!confirm(`将自动删除此存储位置超出最近 ${body.keepLast} 份的计划备份，手动备份不受影响。确认保存？`))return;
      await request(`${envURL(env)}/backup-schedule`,{method:"PUT",body});
      if (active(panel)) return backups(panel,env);
    });
  };
  return items.length>=100 ? "已达 100 份备份上限，清理后继续" : `已保存 ${items.length} 份备份`;
}

export async function toolAction(name,value) {
  const images=$("#image-tools");
  if (images) {
    if (name==="tool-reload-images") return loadImages(images);
    if (name==="tool-update-image") return loadImages(images,"IMAGE_PULL",value);
    if (name==="tool-remove-image" && confirm(`从 ${selectedNode} 移除 ${value}？`)) return loadImages(images,"IMAGE_REMOVE",value);
    return;
  }
  const panel=$("#environment-tools");
  const id=name==="tool-open"?value:panel?.dataset.env;
  const env=state.envs.find(e=>e.id===id)||(id?await request(envPath(id)):null);
  if (!env) throw new Error("环境已改变，请刷新后重试");
  if (name==="tool-open") return openPanel(env);
  if (!active(panel)) return;
  if (name==="tool-tab") return openPanel(env,value);
  if (name==="tool-upload" || name==="tool-unzip") return upload(panel,env,name==="tool-unzip");
  return busy(panel,async()=>{
    switch (name) {
      case "tool-dir": return files(panel,env,value);
      case "tool-new": return editor(panel,env,"","");
      case "tool-zip": return readFile(panel,env,value,true,true);
      case "tool-edit": case "tool-download": return readFile(panel,env,value,name==="tool-download");
      case "tool-mode": {
        const old=Array.from(panel.querySelectorAll("[data-mode]")).find(b=>b.dataset.value===value)?.dataset.mode || "";
        const mode=prompt(`修改 ${value} 的文件权限`,old.padStart(3,"0"));
        if (mode===null || mode===old) return;
        if (!/^[0-7]{3}$/.test(mode)) throw new Error("请输入 3 位八进制权限");
        if (await run(panel,"CHMOD",{path:value,mode})) return files(panel,env,panel.dataset.dir);
        return;
      }
      case "tool-backup": {
        const remote=$("#backup-destination",panel).value==="remote";
        if (await run(panel,"BACKUP",{remote})) return backups(panel,env);
        return;
      }
      case "tool-restore": case "tool-drop": {
        const restore=name==="tool-restore";
        const message=restore?`将 ${value} 恢复到 ${env.name}？同名文件将被覆盖，其他文件会保留。`:`永久删除 ${value}？`;
        if (!confirm(message)) return;
        if (await run(panel,restore?"RESTORE":"DROP_BACKUP",{backupId:value})) {
          await backups(panel,env);
          return restore?"已恢复数据，环境仍处于停止状态":"已删除备份";
        }
      }
    }
  });
}
