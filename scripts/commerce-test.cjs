// TestCommerceBrowser creates an isolated database schema and supplies its own loopback server.
const assert=require("node:assert/strict");
const path=require("node:path");
const { chromium }=require("playwright-core");
const base=process.argv[2], shots=process.env.TEST_CONSOLE_SCREENSHOTS;
assert.match(base,/^http:\/\/127\.0\.0\.1:\d+$/);

async function agent(route,body={}){
  const res=await fetch(`${base}/internal/v1/agents/${route}`,{
    method:"POST",headers:{Authorization:`Bearer ${process.env.TEST_AGENT_TOKEN}`,"Content-Type":"application/json"},
    body:JSON.stringify(body)
  });
  assert(res.ok,`${route}: ${res.status}`);
  if(res.status!==204)return res.json();
}

async function complete(action){
  const task=await agent("local-node-1/tasks/lease");
  assert.equal(task?.action,action);
  const phase=action==="STOP"?"STOPPED":"RUNNING";
  const endpoints=phase==="RUNNING"?[{name:"http",protocol:"TCP",containerPort:80,exposure:"PROJECT",host:"127.0.0.1",hostPort:31415}]:[];
  await agent(`local-node-1/tasks/${task.id}/result`,{leaseToken:task.leaseToken,success:true,phase,endpoints});
  return task;
}

async function layout(page,name,widths=[1440,1024,375,320]){
  for(const width of widths){
    await page.setViewportSize({width,height:width>600?900:812});
    await page.evaluate(()=>document.fonts.ready);
    const overflow=await page.evaluate(()=>[document.documentElement,...document.querySelectorAll(
      "dialog[open],.dialog-body,.workspace,td,button,header,.wrap,article,.tools,#quota,dd,dt,.toolbar")]
      .filter(el=>el.clientWidth&&el.scrollWidth>el.clientWidth+2)
      .map(el=>[el.tagName,el.id,el.className,el.clientWidth,el.scrollWidth]));
    if(shots)await page.screenshot({path:path.join(shots,`commerce-${name}-${width}.png`),fullPage:true});
    assert.deepEqual(overflow,[],`${name} width=${width}`);
  }
  await page.setViewportSize({width:1440,height:900});
}

async function run(browser){
  const errors=[];
  const open=async()=>{
    const page=await browser.newPage({viewport:{width:1440,height:900}});
    page.setDefaultTimeout(9000);
    page.on("pageerror",e=>errors.push(e.message));
    page.on("console",e=>{
      if(e.type()==="error"&&!e.text().startsWith("Failed to load resource"))errors.push(e.text());
    });
    return page;
  };
  await agent("register",{id:"local-node-1",name:"test-commerce",capacity:{cpuMilli:4000,memoryMiB:8192}});
  const admin=await open();
  const sel=s=>admin.locator(s);
  const action=name=>sel(`[data-action="${name}"]:visible`).first().click();
  const field=name=>sel(`#command [name="${name}"]`);
  const nav=async view=>{
    await sel(`nav a[href="#${view}"]`).click();
    await sel(`nav a[href="#${view}"][aria-current]`).waitFor({state:"attached"});
    await sel("#biz-rows").waitFor();
  };
  const submit=async()=>{
    await sel('button[form="command"]').click();
    await sel("dialog").waitFor({state:"hidden"});
  };
  await admin.goto(base);
  await sel('#credentials [name="password"]').fill(process.env.TEST_CONSOLE_PASSWORD);
  await sel('#credentials button[type="submit"]').click();
  await nav("customers");
  await action("biz-new");
  await field("userId").fill("alex");
  await field("name").fill("Alex <业务客户>");
  await field("cpu").fill("1");
  await field("environments").fill("2");
  await layout(admin,"customer-form",[1440,375]);
  await submit();
  await sel("#biz-rows tr:has-text('Alex <业务客户>')").waitFor();
  await layout(admin,"customers");
  await action("biz-partners");
  await action("biz-partner-new");
  await field("projectId").fill("west");
  await field("name").fill("West");
  await layout(admin,"partner-form",[1440,375]);
  await sel('button[form="command"]').click();
  await sel("dialog:has-text('代理商凭据')").waitFor();
  assert.equal(await sel("dialog [data-action=copy]").count(),3);
  await action("close");
  await action("biz-partners");
  await sel("dialog:has-text('West')").waitFor();
  assert.equal(await sel("dialog [data-action=copy]").count(),0);
  await action("close");
  const switchCustomers=async project=>{
    await action("ws-project");
    await sel('#ws-command [name="project"]').selectOption(project);
    await sel('[form="ws-command"]').click();
    await sel('nav a[href="#environments"][aria-current]').waitFor({state:"attached"});
    await nav("customers");
  };
  await switchCustomers("west");
  await sel("#biz-rows .empty").waitFor();
  assert.equal(await sel("#biz-rows tr:has-text('Alex')").count(),0);
  await switchCustomers("");
  await sel("#biz-rows tr:has-text('Alex')").waitFor();
  await nav("products");
  await action("biz-new");
  await field("productId").fill("small");
  await field("name").fill("基础套餐");
  await field("templateId").selectOption("tpl_nginx");
  await field("portCount").fill("1");
  await field("trafficGiB").fill("100");
  await layout(admin,"product-form",[1440,375]);
  await submit();
  await sel("#biz-rows tr:has-text('基础套餐')").waitFor();
  await layout(admin,"products");
  await action("biz-order");
  assert.equal(await field("productId").inputValue(),"small");
  assert.equal(await field("userId").inputValue(),"alex");
  await action("close");
  await nav("orders");
  await sel('#biz-rows[data-busy="0"]').waitFor();
  await action("biz-new");
  await field("orderId").fill("invoice-1");
  await field("name").fill("web-order");
  await layout(admin,"provision",[1440,375]);
  await submit();
  await sel('#biz-rows[data-busy="1"]').waitFor();
  const task=await complete("CREATE");
  assert.equal(task.spec.resources.limits.cpuMilli,500);
  assert.equal(task.spec.ports[0].exposure,"PROJECT");
  assert.equal(task.spec.clientReferenceId,"invoice-1");
  await sel('#biz-rows[data-busy="0"]').waitFor();
  await sel("#biz-rows tr:has-text('invoice-1'):has-text('运行中')").waitFor();
  await layout(admin,"orders");
  await action("biz-detail");
  await sel("dialog:has-text('套餐快照')").waitFor();
  await layout(admin,"detail",[1440,375]);
  await action("close");
  const oldExpiry=await sel("#biz-rows time").textContent();
  await action("biz-renew");
  await field("days").fill("15");
  await layout(admin,"renew",[1440,375]);
  await submit();
  await admin.waitForFunction(previous=>{
    const updated=document.querySelector("#biz-rows time")?.textContent;
    return !!updated&&updated!==previous;
  },oldExpiry);
  await action("biz-adjust");
  await field("action").selectOption("add-traffic");
  await field("gib").fill("12");
  await layout(admin,"adjust",[1440,375]);
  await submit();
  await sel("#biz-rows tr:has-text('112 GiB')").waitFor();
  await action("biz-batch");
  await field("order").check();
  await field("days").fill("1");
  await submit();
  await sel("#biz-status").selectOption("FROZEN");
  await sel("#biz-rows .empty").waitFor();
  await sel("#biz-status").selectOption("ACTIVE");
  await sel("#biz-rows tr:has-text('invoice-1')").waitFor();
  await sel('nav a[href="#environments"]').click();
  const orderRow=sel("#rows tr:has-text('web-order')");
  await orderRow.waitFor();
  assert.equal(await orderRow.locator('[data-action="edit"]').count(),0);
  await orderRow.locator('[data-action="biz-related"]').click();
  await sel("dialog:has-text('套餐快照'):has-text('invoice-1')").waitFor();
  await action("close");
  await sel('nav a[href="#settings"]').click();
  await sel('#brand-form [value="rose"]').check();
  await sel('#brand-form [name="logo"]').setInputFiles(path.join(__dirname,"../internal/api/web/mark.png"));
  const saved=admin.waitForResponse(r=>r.url().endsWith("/admin/brand")&&r.request().method()==="PUT");
  await sel('#brand-form button[type="submit"]').click();
  assert.equal((await saved).status(),204);
  await nav("customers");
  const response=admin.waitForResponse(r=>r.url().endsWith("/projects/prj_demo/sso")&&r.request().method()==="POST");
  await action("biz-sso");
  const {url}=await (await response).json();
  assert(url.startsWith(`${base}/portal/#ticket=`));
  assert.equal(await sel("dialog [data-action=copy]").getAttribute("data-value"),url);
  await action("close");

  // Independent browser contexts prevent an admin cookie from masking a portal login bug.
  const customer=await open();
  const portal=s=>customer.locator(s);
  const state=label=>portal(`article .state:text-is("${label}")`).waitFor();
  await customer.goto(url);
  await state("运行中");
  await portal('html[data-accent="rose"] header img[src^="blob:"]').waitFor();
  await customer.waitForFunction(()=>document.querySelector("header img").naturalWidth>0);
  assert.equal(customer.url(),`${base}/portal/`);
  assert.equal(await portal("#user").textContent(),"Alex <业务客户>");
  assert.match(await portal("article").textContent(),/127\.0\.0\.1:31415/);
  assert.equal(await portal("[data-action=delete]").count(),0);
  await layout(customer,"portal");
  const targets=await agent("local-node-1/targets");
  const sample={...targets[0],containerId:"browser",state:"RUNNING",cpuPercent:35,memoryBytes:1048576,rxBytes:4096,txBytes:6144};
  await agent("local-node-1/samples",[sample]);
  await portal("[data-action=metrics]").click();
  await portal("dialog figure").first().waitFor();
  assert.equal(await portal("dialog figure").count(),4);
  await layout(customer,"portal-metrics",[1440,375]);
  await portal("#cancel").click();
  const replay=await open();
  await replay.goto(url);
  await replay.locator("#notice:has-text('失效')").waitFor();
  assert.equal(await replay.locator("article").count(),0);
  await replay.close();
  for(const [name,phase] of [["stop","已停止"],["start","运行中"],["restart","运行中"],["reinstall","运行中"]]){
    await portal(`[data-action=${name}]`).click();
    if(name==="stop")await layout(customer,"portal-confirm",[375]);
    const accepted=customer.waitForResponse(r=>r.url().endsWith(`/actions/${name}`));
    await portal("#confirm").click();
    assert.equal((await accepted).status(),202);
    await portal("dialog").waitFor({state:"hidden"});
    const operation=await complete(name.toUpperCase());
    assert.equal(operation.environmentId,task.environmentId);
    await portal("#refresh").click();
    await state(phase);
  }
  await customer.reload();
  await state("运行中");
  await customer.setViewportSize({width:375,height:812});
  await portal("#logout").click();
  await portal("#notice:has-text('已退出')").waitFor();
  await portal('html[data-accent="blue"] header img[src="/portal/mark.png"]').waitFor();
  assert.equal(await portal("header strong").textContent(),"mianyuDocker");
  await customer.reload();
  await portal("#notice:has-text('失效')").waitFor();
  assert.equal(await portal("article").count(),0);
  assert.deepEqual(errors,[]);
  console.log("Commerce admin, provisioning, renewal, isolated portal, one-use SSO, start/stop/restart, logout and responsive layouts passed.");
}

(async()=>{
  const browser=await chromium.launch({executablePath:process.env.TEST_CONSOLE_BROWSER,headless:true});
  try{await run(browser)}
  finally{await browser.close()}
})().catch(e=>{console.error(e);process.exitCode=1});
