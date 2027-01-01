// Run through TestConsoleBrowser against a fresh test schema. Only the worker is simulated.
const assert = require("node:assert/strict");
const path = require("node:path");
const { chromium } = require("playwright-core");
const base = process.argv[2];
const shots = process.env.TEST_CONSOLE_SCREENSHOTS;
assert.match(base,/^http:\/\/127\.0\.0\.1:\d+$/);

async function agent(route,body={}) {
  const response = await fetch(`${base}/internal/v1/agents/${route}`,{
    method:"POST",body:JSON.stringify(body),
    headers:{Authorization:`Bearer ${process.env.TEST_AGENT_TOKEN}`,"Content-Type":"application/json"}
  });
  assert(response.ok,`${route}: ${response.status}`);
  if (response.status!==204) return response.json();
}

async function finish(action,phase="RUNNING") {
  const task = await agent("local-node-1/tasks/lease");
  assert.equal(task?.action,action);
  const result = {leaseToken:task.leaseToken,phase,success:phase!=="FAILED"};
  if (phase==="FAILED") {
    result.cleaned=true;
    result.error={code:"IMAGE_PULL_FAILED",retryable:true,message:"test failure"};
  } else if (action==="LOGS") {
    assert.equal(task.logLimit,200);
    result.logs=["application ready","<b>untrusted text</b>"];
  } else if (phase==="RUNNING") {
    result.endpoints=[{name:"http",containerPort:8080,protocol:"TCP",exposure:"PROJECT",
      host:"127.0.0.1",hostPort:31415,url:"http://127.0.0.1:31415"}];
  }
  await agent(`local-node-1/tasks/${task.id}/result`,result);
  return task;
}

async function run(page) {
  const errors = [];
  page.on("pageerror",e=>errors.push(e.message));
  page.on("console",event=>{
    if (event.type()==="error" && !event.text().startsWith("Failed to load resource")) errors.push(event.text());
  });
  page.setDefaultTimeout(8000);
  const sel = s=>page.locator(s);
  const click = a=>sel(`[data-action="${a}"]:visible`).first().click();
  const visible = s=>sel(s).first().waitFor({state:"visible"});
  const shot = async name=>{
    await page.evaluate(()=>document.fonts.ready);
    const overflow = await page.evaluate(()=>[document.documentElement,...document.querySelectorAll("dialog[open],.dialog-body,td,button,.meter,.workspace")]
      .filter(el=>el.clientWidth && el.scrollWidth>el.clientWidth+2).map(el=>[el.tagName,el.className,el.scrollWidth,el.clientWidth]));
    if (shots) await page.screenshot({path:path.join(shots,name+".png"),fullPage:true});
    assert.deepEqual(overflow,[],name);
  };
  const nav = async id=>{
    if (!await sel("nav").isVisible()) await click("nav");
    await sel(`nav a[href="#${id}"]`).click();
    await sel(`nav a[href="#${id}"][aria-current]`).waitFor({state:"attached"});
  };
  const submit = async ()=>{
    await sel('button[form="command"]').click();
    await sel("dialog").waitFor({state:"hidden"});
  };
  const status = async text=>{
    await click("refresh");
    await visible(`tbody .badge:text-is("${text}")`);
  };
  const size = width=>page.setViewportSize({width,height:width<600?812:900});
  await size(1440);
  await page.goto(base);
  await visible("#credentials");
  await shot("login");
  await size(375);
  await shot("login-mobile");
  await sel('[name="password"]').fill(process.env.TEST_CONSOLE_PASSWORD);
  await sel("#credentials button[type=submit]").click();
  await visible("#notice");
  assert(await sel("#add").isDisabled());
  await shot("offline-mobile");
  await agent("register",{id:"local-node-1",name:"test-linux",dockerVersion:"27.0",capacity:{cpuMilli:4000,memoryMiB:8192}});
  await click("refresh");
  await visible("#add:enabled");
  await nav("templates");
  await visible(".admin-list tbody");
  await shot("templates-mobile");
  await click("create");
  await sel('[name="name"]').fill("web-console");
  await shot("create-mobile");
  assert.equal(await sel('[name="disk"]').count(),0);
  assert.equal(await sel('[name="port0"] option[value="PUBLIC"]').count(),0);
  await size(1440);
  await shot("create");
  const create = "**/console/api/v1/projects/prj_demo/environments";
  const keys = [];
  await page.route(create,async route=>{
    if (route.request().method()!=="POST") return route.continue();
    keys.push(route.request().headers()["idempotency-key"]);
    if (keys.length===1) {
      assert.equal((await route.fetch()).status(),202);
      return route.abort();
    }
    return route.continue();
  });
  await sel('button[form="command"]').click();
  await visible("#command .form-error:not(:empty)");
  await submit();
  assert(keys[0] && keys[0]===keys[1]);
  await page.unroute(create);
  await visible(".env-name");
  const created=await finish("CREATE","FAILED");
  assert.equal(created.spec.resources.limits.cpuMilli,500);
  await status("失败");
  await nav("operations");
  await click("retry");
  await submit();
  await finish("CREATE");
  await nav("environments");
  await status("运行中");
  await shot("environments");
  for (const width of [1024,960,800,390,320]) {
    await size(width);
    await shot("environments-"+width);
  }
  await click("detail");
  await visible('#panel a[href="http://127.0.0.1:31415"]');
  await shot("detail-mobile");
  await sel(".tabs [data-action=events]").first().click();
  await visible(".events li");
  const logsRequested = page.waitForRequest(req=>req.url().includes("/logs?"));
  await sel(".tabs [data-action=logs]").first().click();
  await logsRequested;
  await visible("pre");
  await finish("LOGS");
  await visible('pre:has-text("application ready")');
  assert.equal(await sel("pre b").count(),0);
  await click("close");
  await size(1280);
  await click("edit");
  await sel('[name="cpu"]').fill("1.2");
  await sel('[name="ram"]').fill("1024");
  await submit();
  const updated = await finish("UPDATE");
  assert.equal(updated.revision,2);
  assert.equal(updated.spec.resources.requests.cpuMilli,1200);
  assert.equal(updated.spec.resources.limits.memoryMiB,1024);
  await status("运行中");
  await visible('td:has-text("1.2 核")');
  for (const [action,revision] of [["ports",3],["reinstall",4]]) {
    await click("detail");
    await click(action);
    await sel("#command input[type=checkbox]").check();
    await submit();
    const task=await finish(action.toUpperCase());
    assert.equal(task.revision,revision);
    assert.equal(task.desiredState,"RUNNING");
    assert.equal(task.spec.ports[0].exposure,"PROJECT");
    await status("运行中");
  }
  for (const [action,phase] of [["stop","STOPPED"],["start","RUNNING"],["restart","RUNNING"]]) {
    await click(action);
    await submit();
    await finish(action.toUpperCase(),phase);
    await status(phase==="RUNNING"?"运行中":"已停止");
  }
  await nav("operations");
  await shot("operations");
  await sel("#op-status").selectOption("FAILED");
  await visible("tbody tr:only-child .red");
  await click("operation");
  await visible('dialog:has-text("IMAGE_PULL_FAILED")');
  await click("close");
  await nav("nodes");
  await visible(".fleet");
  await shot("nodes");
  await nav("templates");
  await visible(".admin-list tbody");
  await shot("templates");
  await click("admin-clone");
  await sel("#admin-form input[name=name]").fill("my-nginx");
  await shot("template-editor");
  await sel('button[form="admin-form"]').click();
  await visible('tbody tr:has-text("my-nginx")');
  await sel('tbody tr:has-text("my-nginx") [data-action=admin-toggle]').click();
  await sel('button[form="admin-form"]').click();
  await visible('tbody tr:has-text("my-nginx") .green');
  await sel('tbody tr:has-text("my-nginx") [data-action=admin-history]').click();
  await visible('[data-version="2"]');
  await click("close");
  await nav("clients");
  await click("admin-new");
  await sel("#admin-form input[name=name]").fill("partner");
  await sel('button[form="admin-form"]').click();
  await visible("dialog:has-text('一次性密钥')");
  await click("close");
  await visible("tbody tr:has-text('partner')");
  await size(375);
  await shot("clients-mobile");
  await nav("settings");
  await visible("#settings-form");
  await shot("settings-mobile");
  await sel("#settings-form input[name=name]").fill("New Control");
  await sel("#settings-form button[type=submit]").click();
  await visible("#brand-name:text-is('New Control')");
  await click("admin-diagnose");
  await visible("dialog:has-text('数据库迁移')");
  const download=page.waitForEvent("download");
  await click("admin-report");
  assert.equal((await download).suggestedFilename(),"mianyu-diagnostics.json");
  await click("close");
  await nav("audit");
  await visible("#log-search");
  await shot("audit-mobile");
  await size(1024);
  await shot("audit");
  await nav("alerts");
  await visible("#log-search");
  await shot("alerts");
  await nav("api");
  await visible('#content a[download]');
  await size(375);
  await shot("api-mobile");
  await nav("environments");
  await sel("#query").fill("absent");
  await visible(".empty");
  await click("clear");
  await click("delete");
  await submit();
  await finish("DELETE","DELETED");
  await click("refresh");
  await visible(".empty");
  await click("account");
  await click("logout");
  await visible("#credentials");
  await page.reload();
  await visible("#credentials");
  assert.deepEqual(errors,[]);
  console.log("Console lifecycle, replay, offline, retry, ports, reinstall, events, logs, templates, clients, diagnostics and responsive layouts passed.");
}

(async()=>{
  const browser=await chromium.launch({executablePath:process.env.TEST_CONSOLE_BROWSER,headless:true});
  const page=await browser.newPage();
  try {await run(page)}
  catch (error) {
    if (shots) await page.screenshot({path:path.join(shots,"failure.png")});
    throw error;
  } finally {await browser.close()}
})().catch(e=>{console.error(e);process.exitCode=1});
