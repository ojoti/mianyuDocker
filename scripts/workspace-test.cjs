// TestWorkspaceBrowser starts a loopback control plane and an isolated PostgreSQL schema.
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright-core");
const base = process.argv[2], shots = process.env.TEST_CONSOLE_SCREENSHOTS;
assert.match(base, /^http:\/\/127\.0\.0\.1:\d+$/);

const node = "local-node-1";
async function agent(route, body={}) {
  const response = await fetch(`${base}/internal/v1/agents/${route}`, {
    method:"POST", body:JSON.stringify(body),
    headers:{"Content-Type":"application/json", Authorization:`Bearer ${process.env.TEST_AGENT_TOKEN}`}
  });
  assert(response.ok, `${route}: ${response.status}`);
  if (response.status !== 204) return response.json();
}

async function lease(action, kind) {
  const task = await agent(`${node}/tasks/lease`);
  assert.equal(task?.action, action);
  assert.equal(task.tool?.kind, kind);
  assert.equal(task.spec.volumePath, "/workspace");
  return task;
}

const complete = (task, result) => agent(`${node}/tasks/${task.id}/result`,
  {leaseToken:task.leaseToken, success:true, ...result});

async function run(page) {
  const errors = [];
  page.setDefaultTimeout(10000);
  page.on("pageerror", error=>errors.push(error.message));
  page.on("response", response=>{
    const url = new URL(response.url());
    if (response.status() >= 400 && !(response.status()===401 && url.pathname==="/console/api/v1/overview")) {
      errors.push(`${url.pathname}: ${response.status()}`);
    }
  });
  const el = selector=>page.locator(selector);
  const visible = selector=>el(selector).first().waitFor();
  const click = name=>el(`[data-action="${name}"]:visible`).first().click();
  const field = name=>el(`#ws-command [name="${name}"]`);
  const submit = ()=>el('[form="ws-command"]').click();
  const nav = async view=>{
    await el(`nav a[href="#${view}"]`).click();
    await el(`nav a[href="#${view}"][aria-current]`).waitFor();
  };
  const send = async (suffix, action, status=202, method="POST")=>{
    const wait = page.waitForResponse(r=>r.url().endsWith(suffix) && r.request().method()===method);
    await action();
    const response = await wait;
    assert.equal(response.status(), status, `${suffix}: ${response.status()}`);
    if (status!==204) return response.json();
  };
  const tool = async (kind, action)=>{
    const {id} = await send("/admin/tools", action);
    const task = await lease("TOOL", kind);
    assert.equal(task.id, id);
    return task;
  };
  const layout = async name=>{
    for (const width of [1440,375]) {
      await page.setViewportSize({width, height:width===375?812:920});
      await page.evaluate(async()=>{
        window.scrollTo(0,0);
        await document.fonts.ready;
        await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
      });
      const overflow = await page.evaluate(()=>[document.documentElement, ...document.querySelectorAll(
        ".workspace,.ws-section,.ws-dialog,.toolbar,.tool-line,.tools,.tabs,article,dialog[open],dialog[open] .dialog-body,button,td,dd")]
        .filter(x=>x.clientWidth && x.scrollWidth>x.clientWidth+2)
        .map(x=>[x.tagName,x.id,x.className,x.clientWidth,x.scrollWidth]));
      if (shots) await page.screenshot({path:path.join(shots,`workspace-${name}-${width}.png`), fullPage:true});
      assert.deepEqual(overflow, [], `${name} ${width}px: ${JSON.stringify(overflow)}`);
    }
    await page.setViewportSize({width:1440,height:920});
  };

  await agent("register", {id:node,name:"workspace-test",capacity:{cpuMilli:16000,memoryMiB:32768},
    capabilities:{restoreOnCreate:true}});
  await page.goto(base);
  await el('#credentials [name="password"]').fill(process.env.TEST_CONSOLE_PASSWORD);
  await el("#credentials button[type=submit]").click();
  await nav("market");
  await visible('#apps [data-action="ws-enable"]');
  await layout("market");
  await el("#market-query").fill("no-such-template");
  await visible("#apps .empty");
  await el("#market-query").fill("NGINX");
  assert.equal(await el("#apps article").count(), 1);
  assert.equal(await el('#apps [data-action="create"]').getAttribute("data-value"), "tpl_nginx");

  await nav("environments");
  await click("ws-bulk");
  await field("template").selectOption("tpl_nginx");
  await field("prefix").fill("scope");
  await field("count").fill("11");
  await field("cpu").fill("0.3");
  await field("ram").fill("256");
  await layout("bulk");
  await submit();
  await visible('dialog:has-text("批量提交结果")');
  const accepted = el('dialog [data-action="operation"]');
  assert.equal(await accepted.count(), 11, await el("dialog").innerText());
  const ids = new Set(await accepted.evaluateAll(buttons=>buttons.map(b=>b.dataset.value)));
  assert.equal(ids.size, 11);
  for (let i=0;i<11;i++) {
    const task = await lease("CREATE");
    assert(ids.delete(task.operationId));
    assert.equal(task.spec.resources.limits.cpuMilli, 300);
    assert.equal(task.spec.resources.limits.memoryMiB, 256);
    await complete(task, {phase:"RUNNING"});
  }
  await click("close");
  await click("refresh");
  await visible('#rows tbody tr:nth-child(10):has-text("运行中")');
  await layout("environments");
  const names = ()=>el("#rows .env-name").allTextContents();
  const first = await names();
  assert.equal(first.length, 10);
  await click("env-next");
  await visible('#rows .pager:has-text("第 2 页")');
  assert.deepEqual(await names(), ["scope-1"]);
  assert(await el('[data-action="env-next"]').isDisabled());
  await click("env-prev");
  await visible('#rows .pager:has-text("第 1 页")');
  assert.deepEqual(await names(), first);
  await el("#query").fill("scope-11");
  await visible('#rows .pager:has-text("本页 1 个环境")');
  const source = await el("#rows .env-name").getAttribute("data-value");
  await el("#rows .env-name").click();
  const files = await tool("FILES", ()=>click("tool-open"));
  assert.equal(files.environmentId, source);
  await complete(files, {tool:{files:[]}});

  // Exercise the real xterm bundle, both directions of the frame queue and clean disconnect.
  const tty = await tool("PTY", ()=>el('[data-action="tool-tab"][data-value="pty"]').click());
  await visible(".terminal-screen .xterm-screen");
  assert.equal(tty.environmentId, source);
  const frame = (data="")=>agent(`${node}/terminal/${tty.id}`,
    {lease:tty.leaseToken,data:Buffer.from(data).toString("base64")});
  let dimensions = await frame("workspace-ready\r\n");
  await visible('#environment-tools .tool-status:has-text("已连接")');
  if (!dimensions.cols) dimensions = await frame();
  assert(dimensions.cols >= 10 && dimensions.rows >= 2);
  const input = page.waitForResponse(r=>r.url().endsWith(`/admin/terminal/${tty.id}`) && r.request().postDataJSON().data);
  await el(".terminal-screen textarea").focus();
  await page.keyboard.press("x");
  await input;
  assert.equal(Buffer.from((await frame()).data, "base64").toString(), "x");
  await layout("terminal");
  const closed = page.waitForResponse(r=>r.url().endsWith(`/admin/terminal/${tty.id}`) && r.request().postDataJSON().close);
  await el("#tty-close").click();
  await closed;
  assert.equal((await frame()).close, true);
  await complete(tty, {tool:{}});
  await visible('#environment-tools .tool-status:has-text("连接已关闭")');
  await click("close");

  await nav("backups");
  await click("ws-pick");
  await field("q").fill("scope-11");
  await field("id").selectOption(source);
  const backup = await tool("BACKUP", submit);
  assert.equal(backup.environmentId, source);
  const archive = {backupId:backup.tool.backupId,size:1048576,digest:"a".repeat(64)};
  await complete(backup, {tool:archive});
  await click("refresh");
  await visible('.ws-section tr:has-text("scope-11"):has-text("未校验")');
  await visible(`.ws-section tr:has-text("${backup.id}"):has-text("成功")`);
  const verify = await tool("VERIFY_BACKUP", ()=>click("ws-verify"));
  assert.equal(verify.tool.backupId, archive.backupId);
  assert.equal(verify.tool.digest, archive.digest);
  await complete(verify, {tool:archive});
  await click("refresh");
  await visible('.ws-section tr:has-text("scope-11"):has-text("已校验")');
  await visible(`.ws-section tr:has-text("${verify.id}"):has-text("成功")`);
  await layout("backups");
  await click("ws-archive-info");
  await visible(`dialog:has-text("${archive.digest}")`);
  await layout("archive");
  await click("close");

  await click("ws-from-backup");
  assert.equal(await field("archive").inputValue(), archive.backupId);
  assert.equal(await field("node").inputValue(), node);
  await field("name").fill("restored-copy");
  await layout("clone");
  const copy = await send(`/environments/${source}/actions/clone`, submit);
  const clone = await lease("CREATE");
  assert.equal(clone.environmentId, copy.environmentId);
  assert.notEqual(clone.environmentId, source);
  assert.equal(clone.initialRestore.sourceEnvironmentId, source);
  assert.equal(clone.initialRestore.backupId, archive.backupId);
  assert.equal(clone.initialRestore.digest, archive.digest);
  await complete(clone, {phase:"RUNNING"});
  await nav("copies");
  await visible('.ws-section tr:has-text("scope-11"):has-text("restored-copy"):has-text("成功")');
  await layout("copies");
  await nav("operations");
  await visible('tr:has-text("restored-copy"):has-text("成功")');
  await click("op-next");
  await visible('.pager:has-text("第 2 页")');
  assert.equal(await el("#content tbody tr").count(), 2);

  await nav("settings");
  await visible('#release-panel:has-text("尚未检查"):has-text("未连接")');
  await el('#brand-form [value="teal"]').check();
  const logo = await page.evaluate(()=>{
    const canvas=document.createElement("canvas");
    canvas.width=canvas.height=32;
    const ctx=canvas.getContext("2d");
    ctx.fillStyle="#007765";
    ctx.fillRect(0,0,32,32);
    ctx.fillStyle="#fff";
    ctx.fillRect(6,6,8,20);
    ctx.fillRect(18,6,8,12);
    return canvas.toDataURL("image/png").split(",")[1];
  });
  await el('#brand-form [name="logo"]').setInputFiles({name:"mark.png",mimeType:"image/png",buffer:Buffer.from(logo,"base64")});
  await send("/admin/brand", ()=>el('#brand-form button[type="submit"]').click(), 204, "PUT");
  await visible('html[data-accent="teal"] #shell .brand img[src^="blob:"]');
  await page.reload();
  await visible('html[data-accent="teal"] #brand-form [value="teal"]:checked');
  await page.waitForFunction(()=>document.querySelector("#shell .brand img")?.naturalWidth===32);
  await visible('#release-panel:has-text("尚未检查")');
  // Never contact a release service or launch an update from a browser test.
  await page.route("**/admin/updates?check=true", route=>route.fulfill({
    json:{current:"2.0.0",latest:"2.0.1",available:true,enabled:false,status:"IDLE"}
  }));
  await click("ws-check");
  await visible('#release-panel:has-text("2.0.1"):has-text("可升级")');
  assert(await el("#update-now").isDisabled());
  await layout("settings");
  assert.deepEqual(errors, []);
  console.log("Workspace market, batch, pagination, xterm, snapshots, clone, branding and updates passed.");
}

(async()=>{
  const browser = await chromium.launch({executablePath:process.env.TEST_CONSOLE_BROWSER,headless:true});
  const page = await browser.newPage({viewport:{width:1440,height:920}});
  try { await run(page); }
  catch (error) {
    if (shots) await page.screenshot({path:path.join(shots,"workspace-failure.png"),fullPage:true});
    throw error;
  } finally { await browser.close(); }
})().catch(error=>{console.error(error);process.exitCode=1});
