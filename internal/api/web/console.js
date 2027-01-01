import { $, envPath, icon, pages, problem, projectPath, request, state, toast, verb } from "./core.js";
import { environmentRows, render } from "./views.js";
import { configure, confirmAction } from "./forms.js";
import { showEnvironment, showLoading, showOperation } from "./details.js";
import { showFleetPage, fleetAction } from "./fleet.js";
import { showToolsPage, toolAction } from "./tools.js";
import { showCommercePage, commerceAction } from "./commerce.js";
import { showAdminPage, adminAction } from "./admin.js";

const extraPages = {
  nodes:showFleetPage,images:showToolsPage,products:showCommercePage,customers:showCommercePage,orders:showCommercePage,
  templates:showAdminPage,settings:showAdminPage,clients:showAdminPage,audit:showAdminPage,alerts:showAdminPage
};

const dialog = $("#dialog"), shell = $("#shell"), login = $("#login"), credentials = $("#credentials");
const pending = new Set();
let generation = 0, timer;

function account(open) {
  $("#logout").hidden = !open;
  $(".profile").setAttribute("aria-expanded",String(open));
}

function reveal(show) {
  const button = $('[data-action="reveal"]');
  credentials.elements.password.type = show ? "text" : "password";
  button.innerHTML = icon(show?"eye-off":"eye");
  button.title = show?"隐藏密码":"显示密码";
  button.setAttribute("aria-label",button.title);
}

function signOut(message="") {
  state.session++;
  generation++;
  clearTimeout(timer);
  pending.clear();
  account(false);
  dialog.close();
  dialog.replaceChildren();
  shell.hidden=true;
  shell.classList.remove("drawer");
  $("#content").replaceChildren();
  $("#toast").hidden=true;
  Object.assign(state,{overview:null,templates:[],envs:[],ops:[],query:"",phase:"",page:1,cursors:[""],next:"",opStatus:""});
  login.hidden=false;
  credentials.reset();
  reveal(false);
  $(".form-error",credentials).textContent=message;
  $("#service").textContent="";
}

function currentView() {
  const hash = location.hash.slice(1);
  return Object.hasOwn(pages,hash) ? hash : "environments";
}

async function allEnvironments(project) {
  const items = [];
  let cursor = "";
  do {
    const result = await request(`${project}/environments?limit=200&cursor=${encodeURIComponent(cursor)}`);
    items.push(...result.items);
    cursor = result.nextCursor;
  } while (cursor);
  return items;
}

async function refresh(manual=false, poll=false) {
  const version = ++generation;
  clearTimeout(timer);
  const button = $('[data-action="refresh"]');
  if (manual) button.classList.add("spinning");
  try {
    if (poll && state.view==="orders" && !pending.size) {
      if (dialog.open || document.activeElement?.id==="biz-search") return;
      await showCommercePage(true);
      if (version===generation) $("#notice").hidden=true;
      return;
    }
    const overview = await request("/overview");
    if (version !== generation) return;
    const project = projectPath(overview.projectId);
    const view = currentView();
    const params = new URLSearchParams({limit:10,status:state.opStatus,cursor:state.cursors.at(-1)});
    const [templates,envs,history,tracked] = await Promise.all([
      request(`${project}/environment-templates`), allEnvironments(project),
      view==="operations" ? request(`${project}/operations?${params}`) : null,
      Promise.all([...pending].map(id=>request(`/operations/${encodeURIComponent(id)}`)))
    ]);
    if (version !== generation) return;
    Object.assign(state,{overview,envs,templates:templates.items,view});
    if (history) Object.assign(state,{ops:history.items,next:history.nextCursor});
    login.hidden=true;
    shell.hidden=false;
    render();
    if (extraPages[view]) await extraPages[view]();
    if (version !== generation) return;
    for (const op of tracked) {
      if (["QUEUED","RUNNING"].includes(op.status)) continue;
      pending.delete(op.id);
      const status = op.status==="SUCCEEDED"?"成功":op.status==="CANCELED"?"已取消":`失败：${problem(op.error)}`;
      toast(`${op.environmentName} · ${verb(op.type)}${status}`,op.status==="FAILED");
    }
  } catch (e) {
    if (version!==generation) return;
    if (shell.hidden) {
      if (e.status!==401) $(".form-error",credentials).textContent=e.message;
    } else {
      $("#notice").hidden=false;
      $("#notice").textContent=`刷新失败：${e.message}，当前显示上次数据。`;
    }
  } finally {
    if (version===generation) {
      button.classList.remove("spinning");
      const busy = pending.size || state.envs.some(e=>!["RUNNING","STOPPED","FAILED"].includes(e.status.phase));
      const ordersBusy = state.view==="orders" && $("#biz-rows")?.dataset.busy==="1";
      if (!shell.hidden && !document.hidden && (ordersBusy || !extraPages[state.view] || ["nodes","alerts"].includes(state.view))) {
        timer=setTimeout(()=>refresh(false,true),ordersBusy || busy?2000:20000);
      }
    }
  }
}

async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    toast("已复制");
  } catch {toast("复制失败，请使用 HTTPS 或手动复制",true)}
}

async function action(name,value) {
  if (name==="account") return account($("#logout").hidden);
  account(false);
  if (name.startsWith("tool-")) return toolAction(name,value);
  if (name.startsWith("fleet-")) return fleetAction(name,value);
  if (name.startsWith("biz-")) return commerceAction(name,value);
  if (name.startsWith("admin-")) return adminAction(name,value);
  switch (name) {
    case "reveal": return reveal(credentials.elements.password.type==="password");
    case "logout":
      await request("/logout",{method:"POST"});
      return signOut();
    case "nav": return shell.classList.toggle(matchMedia("(max-width: 920px)").matches?"drawer":"collapsed");
    case "nodes": location.hash="nodes";return;
    case "refresh": return refresh(true);
    case "close": if (!dialog.dataset.busy) dialog.close();return;
    case "copy": return copyText(value);
    case "copy-logs": return copyText($("pre",dialog).textContent);
    case "clear": Object.assign(state,{phase:"",query:"",page:1});return render();
    case "env-next": state.page++;break;
    case "env-prev": state.page--;break;
    case "op-next":
      if (!state.next || state.cursors.at(-1)===state.next) return;
      state.cursors.push(state.next);
      return refresh(true);
    case "op-prev": if (state.cursors.length>1) state.cursors.pop();return refresh(true);
    case "create": return configure(value);
    case "detail": case "events": case "logs": return showEnvironment(value,name);
    case "operation": return showOperation(value);
    case "retry": {
      const op = await showLoading(`/operations/${encodeURIComponent(value)}`,"重试");
      if (op) confirmAction(name,op);
      return;
    }
    case "start": case "stop": case "restart": case "delete": case "edit": case "reinstall": case "ports": {
      const env = await showLoading(envPath(value),"环境配置");
      if (env) return name==="edit"?configure(null,env):confirmAction(name,env);
      return;
    }
    default: return;
  }
  $("#rows").innerHTML = environmentRows();
}

credentials.onsubmit = async event=>{
  event.preventDefault();
  const button = $('button[type="submit"]',credentials);
  if (button.disabled) return;
  button.disabled=true;
  $(".form-error",credentials).textContent="";
  generation++;
  try {
    await request("/login",{method:"POST",body:Object.fromEntries(new FormData(credentials))});
    credentials.reset();
    reveal(false);
    state.session++;
    await refresh();
  } catch (e) {$(".form-error",credentials).textContent=e.message}
  finally {button.disabled=false}
};

document.addEventListener("click",event=>{
  if (event.target.closest("nav a")) shell.classList.remove("drawer");
  const button = event.target.closest("[data-action]");
  if (!button) return account(false);
  action(button.dataset.action,button.dataset.value).catch(e=>toast(e.message,true));
});
document.addEventListener("keydown",event=>{
  if (event.key==="Escape") {account(false);shell.classList.remove("drawer")}
});
$("#content").addEventListener("input",({target})=>{
  if (target.id==="query" || target.id==="phase") {
    state[target.id]=target.value;
    state.page=1;
    $("#rows").innerHTML=environmentRows();
  }
  if (target.id==="op-status") {
    state.opStatus=target.value;
    state.cursors=[""];
    refresh(true);
  }
});
window.addEventListener("hashchange",()=>{
  if (shell.hidden) return;
  if (!dialog.dataset.busy) dialog.close();
  shell.classList.remove("drawer");
  refresh(true);
});
window.addEventListener("accepted",({detail})=>{
  pending.add(detail.operationId);
  state.cursors=[""];
  state.page=1;
  if (detail.resolvedTemplateVersion) {
    state.query=state.phase="";
    location.hash="environments";
  }
  toast("任务已提交");
  refresh();
});
window.addEventListener("expired",()=>{
  if (!shell.hidden) signOut("登录已过期，请重新登录");
});
window.addEventListener("admin-change",()=>refresh(true));
document.addEventListener("visibilitychange",()=>{
  if (document.hidden) clearTimeout(timer);
  else if (!shell.hidden && state.view==="orders") refresh(false,true);
  else if (!shell.hidden && !dialog.open && !["settings","images"].includes(state.view)) refresh();
});
$("#service").textContent="正在连接控制面...";
refresh().finally(()=>{$("#service").textContent=""});
