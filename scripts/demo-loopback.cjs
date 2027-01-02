// Local preview only. No shell, Docker socket, user files or upstream proxy.
"use strict";
const http = require("node:http");
const {once} = require("node:events");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const mark = readFileSync(join(__dirname, "../internal/api/web/mark.png"));
const host = "127.0.0.1";
const instances = new Map();

function log(env, message) {
  env.logs.push(`${new Date().toISOString()} [DEMO] ${message}`);
  if (env.logs.length > 200) env.logs.shift();
}

function page(env) {
  return `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>${env.name} · mianyuDocker</title><link rel="icon" href="/mark.png">
<style>
*{box-sizing:border-box}body{margin:0;color:#172942;background:#fff;font:15px/1.6 "Segoe UI","Microsoft YaHei",sans-serif}
header,main{width:min(92%,680px);margin:auto}header{display:flex;align-items:center;gap:10px;padding:24px 0;border-bottom:1px solid #dce4ec}
header span{margin-left:auto;font-size:13px;color:#56677b}main{padding:72px 0}strong{color:#087763;font-size:14px}
h1{font-size:32px;line-height:1.25;margin:10px 0 28px;overflow-wrap:anywhere}dl{display:grid;grid-template-columns:1fr 1fr;margin-bottom:30px}
dt,dd{border-top:1px solid #e1e8ee;margin:0;padding:13px 0}dt,small{color:#556780}dd{text-align:right;font-weight:600}
a{color:#175bd8}small{display:block;margin-top:30px;font-size:14px}@media(max-width:480px){main{padding:40px 0}h1{font-size:26px}}
</style></head><body><header><img width="32" height="32" alt="" src="/mark.png"><b>mianyuDocker</b><span>本机模拟</span></header>
<main><strong>HTTP 服务在线</strong><h1>${env.name}</h1>
<dl><dt>CPU 配置</dt><dd>${env.cpu/1000} 核</dd><dt>内存配置</dt><dd>${env.memory} MiB</dd>
<dt>本机端口</dt><dd>${env.port}</dd><dt>页面访问次数</dt><dd>${env.visits}</dd></dl>
<a href="/healthz">健康检查 JSON</a><small>当前由本机模拟节点响应，未运行 Docker 容器。资源配置和监控曲线仅用于演示。</small></main></body></html>`;
}

function serve(env, req, res) {
  res.setHeader("Cache-Control", "no-store");
  res.setHeader("X-Content-Type-Options", "nosniff");
  res.setHeader("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'");
  res.setHeader("Connection", "close");
  if (req.headers.host !== `${host}:${env.port}`) return res.writeHead(403).end();
  if (!["GET","HEAD"].includes(req.method)) return res.writeHead(405, {Allow:"GET, HEAD"}).end();
  const path = req.url.split("?", 1)[0];
  let body, type;
  switch (path) {
    case "/":
      if (req.method === "GET") env.visits++;
      body = page(env);
      type = "text/html; charset=utf-8";
      break;
    case "/healthz":
      body = JSON.stringify({status:"ok", simulated:true, name:env.name, cpuMilli:env.cpu, memoryMiB:env.memory});
      type = "application/json";
      break;
    case "/mark.png":
      body = mark;
      type = "image/png";
      break;
    default:
      return res.writeHead(404).end();
  }
  if (path !== "/mark.png") log(env, `${req.method} ${path} 200`);
  env.rx += req.socket.bytesRead;
  if (req.method === "GET") env.tx += Buffer.byteLength(body);
  res.writeHead(200, {"Content-Type":type}).end(body);
}

async function listen(env) {
  const server = http.createServer({requestTimeout:5000,headersTimeout:5000}, (req,res)=>serve(env,req,res));
  server.maxConnections = 32;
  try {
    server.listen(env.port || 0, host);
    await once(server, "listening");
  } catch (err) {
    if (!env.port || err.code !== "EADDRINUSE") throw err;
    server.listen(0, host);
    await once(server, "listening");
  }
  env.server = server;
  env.port = server.address().port;
}

async function close(env) {
  if (!env.server) return;
  const server = env.server;
  env.server = null;
  const closed = once(server, "close");
  server.close();
  server.closeAllConnections();
  await closed;
}

async function handle(task) {
  const {environmentId:id, action, desiredState:state, spec} = task;
  const env = instances.get(id) || {logs:[], visits:0, rx:0, tx:0};
  if (action === "LOGS") {
    const since = task.logSince ? Date.parse(task.logSince) : 0;
    return {logs:env.logs.filter(line=>Date.parse(line.slice(0,24))>=since).slice(-(task.logLimit||200))};
  }
  if (state === "DELETED") {
    await close(env);
    instances.delete(id);
    return {endpoints:[]};
  }
  const {cpuMilli, memoryMiB} = spec.resources.limits;
  env.name = /^[a-z0-9-]{1,63}$/.test(spec.name) ? spec.name : "demo";
  env.cpu = Number(cpuMilli);
  env.memory = Number(memoryMiB);
  env.state = state;
  const port = spec.templateId === "tpl_nginx" && spec.ports?.find(p=>
    p.protocol==="TCP" && p.exposure==="PROJECT" && p.containerPort===8080);
  if (!port || state !== "RUNNING" || ["RESTART","REINSTALL"].includes(action)) await close(env);
  if (state === "RUNNING" && port && !env.server) await listen(env);
  instances.set(id,env);
  log(env, `${action} ${state} | ${env.cpu}m CPU, ${env.memory} MiB | simulated workload`);
  return {endpoints:env.server ? [{...port, host, hostPort:env.port, url:`http://${host}:${env.port}/`}] : []};
}

function samples(targets) {
  const result = [];
  for (const target of targets) {
    const env = instances.get(target.environmentId);
    if (!env) continue;
    const running = env.state === "RUNNING";
    const wave = Math.sin(Date.parse(target.collectedAt)/19000 + env.visits);
    result.push({...target, state:env.state, containerId:`demo-${target.environmentId}`,
      cpuPercent:running ? env.cpu/10 * (0.09 + 0.06*wave) : 0,
      memoryBytes:running ? Math.floor(env.memory*1048576*(0.24 + 0.02*wave)) : 0,
      diskBytes:0, rxBytes:env.rx, txBytes:env.tx});
  }
  return result;
}

module.exports = {handle, samples};
