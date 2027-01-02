export const $ = (query, root = document) => root.querySelector(query);
export const esc = value => String(value ?? "").replace(/[&<>"']/g, c =>
  ({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;"}[c]));
export const icon = id => `<svg aria-hidden="true"><use href="/assets/icons.svg#${id}"/></svg>`;
export const tool = (action, id, title, value = "", extra = "") =>
  `<button type="button" class="tool ${extra}" data-action="${action}" data-value="${esc(value)}" aria-label="${title}" title="${title}">${icon(id)}</button>`;
export const phaseNames = {
  PENDING:"待处理",SCHEDULING:"调度中",PULLING_IMAGE:"拉取镜像",PROVISIONING:"启动中",RUNNING:"运行中",
  STOPPING:"停止中",STOPPED:"已停止",UPDATING:"更新中",EXPIRING:"回收中",FAILED:"失败",DELETING:"删除中",DELETED:"已删除",
  QUEUED:"排队中",SUCCEEDED:"成功",CANCELED:"已取消",READY:"节点在线",UNREACHABLE:"节点离线",UNREGISTERED:"未注册",DRAINING:"排空中",
  REGISTERING:"注册中",DISABLED:"已停用",ACTIVE:"已启用",DEPRECATED:"历史版本"
};
export const verbs = {CREATE:"创建",UPDATE:"改配",DELETE:"删除",START:"启动",STOP:"停止",RESTART:"重启",RETRY:"重试",REINSTALL:"重装",PORTS:"修改端口"};
export const verb = type => verbs[type.split("_")[0]] || esc(type);
export function badge(phase, operation = false) {
  const tone = ["FAILED","UNREACHABLE","UNREGISTERED"].includes(phase) ? "red" :
    ["SUCCEEDED","READY","ACTIVE"].includes(phase) || (!operation && phase==="RUNNING") ? "green" :
    ["STOPPED","CANCELED","DELETED","DISABLED","DEPRECATED"].includes(phase) ? "gray" : "blue";
  const text = operation && phase==="RUNNING" ? "执行中" : phaseNames[phase] || phase;
  return `<span class="badge ${tone}"><i></i>${esc(text)}</span>`;
}
export function time(value) {
  if (!value) return "未上报";
  const d = new Date(value);
  const n = v => String(v).padStart(2,"0");
  return `${d.getFullYear()}-${n(d.getMonth()+1)}-${n(d.getDate())} ${n(d.getHours())}:${n(d.getMinutes())}:${n(d.getSeconds())}`;
}
export const memory = mib => mib && mib % 1024 === 0 ? `${mib / 1024} GiB` : `${mib} MiB`;
export const cores = milli => `${milli / 1000} 核`;
export const empty = (text, action = "") => `<div class="empty"><img src="/assets/empty.png" alt=""><strong>${text}</strong>${action}</div>`;
export const pair = (label, value) => `<dt>${label}</dt><dd>${value}</dd>`;
export const copy = text => `<span class="copy">${esc(text)}${tool("copy","copy","复制",text)}</span>`;
export const option = (value,label,selected) => `<option value="${esc(value)}" ${selected?"selected":""}>${esc(label)}</option>`;
export const uid = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), x => x.toString(16).padStart(2,"0")).join("");
export const envPath = id => `/environments/${encodeURIComponent(id)}`;
export const projectPath = id => `/projects/${encodeURIComponent(id)}`;
export const state = {overview:null, templates:[], envs:[], view:"environments", query:"", phase:"", page:1,
  envCursors:[""],envNext:"",sort:"latest",selected:new Set(),project:"",ops:[], cursors:[""], next:"", opStatus:"", session:0};
export const pages = {
  environments:["环境管理","boxes"],market:["应用市场","layout-grid"],templates:["环境模板","layers"], images:["镜像管理","container"],
  backups:["备份与快照","database"],copies:["克隆与迁移","copy"],routes:["域名路由","network"],
  nodes:["节点与配额","server"],operations:["操作记录","history"],
  products:["产品套餐","layout-grid"],customers:["客户管理","user"],orders:["订单管理","file-text"],
  alerts:["告警中心","circle-alert"],audit:["审计日志","shield-check"],
  clients:["API 客户端","key-round"],api:["API 对接","code-xml"],deliveries:["回调投递","history"],settings:["系统设置","settings-2"]
};
const messages = {
  UNAUTHORIZED:"账号、密码或动态口令不正确",FORBIDDEN:"当前配置或权限不允许此操作",VALIDATION_ERROR:"参数不符合要求，请检查输入",
  QUOTA_EXCEEDED:"项目配额不足，请释放资源后重试",CAPACITY_UNAVAILABLE:"节点离线或剩余容量不足",
  CAPABILITY_UNSUPPORTED:"当前节点或模板不支持此配置",STATE_CONFLICT:"环境名称重复或当前状态不允许该操作，请刷新后检查",
  IDEMPOTENCY_KEY_REUSED:"请求编号已使用，请重新打开表单",SPEC_VERSION_CONFLICT:"配置已被修改，请关闭表单并刷新后重试",
  RUNTIME_UNAVAILABLE:"服务暂不可用，请检查节点后重试",ENVIRONMENT_NOT_FOUND:"找不到该环境",OPERATION_NOT_FOUND:"找不到该任务",
  RATE_LIMITED:"请求过多，请稍后重试",IMAGE_PULL_FAILED:"镜像拉取失败",CONTAINER_CREATE_FAILED:"创建或健康检查失败",
  CONTAINER_START_FAILED:"启动失败",REBUILD_ROLLED_BACK:"重建失败，已恢复原服务",CLEANUP_FAILED:"资源清理未确认，请检查节点",RUNTIME_ERROR:"容器运行时错误"
};
export const problem = err => messages[err?.code] || err?.message || "请求未完成";
export async function request(path, options = {}) {
  const authPath = path==="/login" || path==="/logout";
  const {method="GET", body, key, etag} = options;
  const headers = {"X-Mianyu-Console":"1"};
  if(!authPath && state.project) headers["X-Mianyu-Project"]=state.project;
  if (body) headers["Content-Type"] = "application/json";
  if (key) headers["Idempotency-Key"] = key;
  if (etag) headers["If-Match"] = etag;
  const session = state.session;
  let res;
  try {
    res = await fetch((authPath ? "/console" : "/console/api/v1") + path,
      {method,headers,body:body ? JSON.stringify(body) : undefined,cache:"no-store",signal:AbortSignal.timeout(20000)});
  } catch {
    throw new Error("无法连接控制面，请检查网络后重试");
  }
  if (session!==state.session) throw new Error("会话已更换");
  if (res.status===204) return null;
  const data = await res.json().catch(()=>null);
  if (session!==state.session) throw new Error("会话已更换");
  if (!res.ok || !data) {
    if (res.status===401 && !authPath) window.dispatchEvent(new Event("expired"));
    const message = res.status===404 && !data ? "控制台未启用，请重新运行安装器" : problem(data?.error);
    throw Object.assign(new Error(message),{status:res.status,requestId:data?.requestId});
  }
  return data;
}
let timeout;
export function toast(message,bad=false) {
  const el = $("#toast");
  clearTimeout(timeout);
  el.textContent = message;
  el.hidden = false;
  el.classList.toggle("error",bad);
  timeout = setTimeout(()=>{el.hidden=true},4000);
}
