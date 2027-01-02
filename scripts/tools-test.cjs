// Run via TestToolsBrowser in a fresh schema. Only the Agent is simulated.
const assert = require("node:assert/strict");
const path = require("node:path");
const fs = require("node:fs/promises");
const {chromium} = require("playwright-core");
const base = process.argv[2], shots = process.env.TEST_CONSOLE_SCREENSHOTS;
assert.match(base,/^http:\/\/127\.0\.0\.1:\d+$/);

async function agent(route,payload={}) {
  const response = await fetch(`${base}/internal/v1/agents/local-node-1/tasks/${route}`,{
    method:"POST",body:JSON.stringify(payload),
    headers:{"Content-Type":"application/json",Authorization:`Bearer ${process.env.TEST_AGENT_TOKEN}`}
  });
  assert(response.ok,`Agent ${route} failed: ${response.status}`);
  if (response.status!==204) return response.json();
}

const image = "registry.example.test:5000/mianyu/example:test";
const repos = new Set(["nginx:alpine"]);
const data = new Map([["note.txt",Buffer.from("<b>plain text</b>")]]);
const digest = "a".repeat(64);
let backupId;
const actions = [];
const mode = new Map();
async function complete(id) {
  const task = await agent("lease");
  assert.equal(task?.id,id);
  assert.equal(task.action,"TOOL");
  const q = task.tool, tool = {};
  actions.push(q.kind);
  if (q.environmentId) {
    assert.equal(task.spec.volumePath,"/workspace");
    assert.equal(q.environmentId,task.environmentId);
  }
  switch (q.kind) {
    case "IMAGE_LIST":
      tool.images=Array.from(repos,ref=>({ref,id:"sha256:"+digest,size:123456789,created:1700000000}));
      break;
    case "IMAGE_PULL": assert.equal(q.image,image);repos.add(image);break;
    case "IMAGE_REMOVE": assert.equal(q.image,image);repos.delete(image);break;
    case "FILES":
      tool.files=Array.from(data,([name,body])=>({name,dir:false,size:body.length,mode:mode.get(name)||"600"}));
      break;
    case "READ": tool.data=data.get(q.path).toString("base64");break;
    case "WRITE": data.set(q.path,Buffer.from(q.data||"","base64"));break;
    case "CHMOD": mode.set(q.path,q.mode);break;
    case "TERMINAL":
      assert.equal(q.command,"pwd");
      tool.output="/workspace\n<b>literal</b>";
      break;
    case "BACKUP":
      backupId=q.backupId;
      assert.match(backupId,/^bak_[0-9a-f]{32}$/);
      assert(q.remote);
      Object.assign(tool,{backupId,size:4096,digest});
      break;
    case "RESTORE": case "DROP_BACKUP":
      assert.equal(q.backupId,backupId);
      assert(q.remote);
      assert.equal(q.digest,digest);
      Object.assign(tool,{backupId,digest});
      break;
    default: assert.fail(`unexpected tool kind ${q.kind}`);
  }
  await agent(`${id}/result`,{leaseToken:task.leaseToken,success:true,tool});
}

async function run(page) {
  const errors=[];
  page.setDefaultTimeout(9000);
  page.on("pageerror",e=>errors.push(e.message));
  page.on("console",e=>{if(e.type()==="error" && !e.text().startsWith("Failed to load resource")) errors.push(e.text())});
  page.on("dialog",async d=>{
    if (d.type()==="prompt") await d.accept("640");
    else if (d.type()==="confirm") await d.accept();
    else {errors.push("unexpected dialog");await d.dismiss()}
  });
  page.on("response",async res=>{
    if (res.url()!==base+"/console/api/v1/admin/tools" || res.request().method()!=="POST") return;
    try {
      assert.equal(res.status(),202);
      await complete((await res.json()).id);
    } catch (e) { errors.push(e.message);console.error(e); }
  });
  const el = selector=>page.locator(selector);
  const click = action=>el(`[data-action="${action}"]:visible`).first().click();
  const visible = selector=>el(selector).first().waitFor({state:"visible"});
  const tab = name=>el(`[data-action="tool-tab"][data-value="${name}"]`).first().click();
  const ready = ()=>visible("#environment-tools fieldset:enabled");
  const nav = async name=>{
    if (!await el("nav").isVisible()) await click("nav");
    await el(`nav a[href="#${name}"]`).click();
  };
  const shot = async (name,width)=>{
    await page.setViewportSize({width,height:width<600?812:910});
    await page.evaluate(()=>document.fonts.ready);
    const overflow=await page.evaluate(()=>[document.documentElement,...document.querySelectorAll(
      "dialog[open],dialog[open] .dialog-body,.tool-fields,.tool-line,.tool-row,td,button,.workspace")]
      .filter(e=>e.clientWidth && e.scrollWidth>e.clientWidth+2)
      .map(e=>[e.tagName,e.className,e.scrollWidth,e.clientWidth]));
    if (shots) await page.screenshot({path:path.join(shots,`tools-${name}-${width}.png`),fullPage:true});
    assert.deepEqual(overflow,[],`${name} at ${width}px: ${JSON.stringify(overflow)}`);
  };
  await page.goto(base);
  await el('[name="password"]').fill(process.env.TEST_CONSOLE_PASSWORD);
  await el("#credentials button[type=submit]").click();
  await visible(".env-name");
  await nav("images");
  await visible("#image-list td:has-text('nginx:alpine')");
  await el("#image-name").fill(image);
  await el("#image-pull button").click();
  await visible("#image-list td:has-text('registry.example.test')");
  await shot("images",1440);
  await shot("images",375);
  await el("#image-filter").fill("registry.");
  assert.equal(await el("#image-list tbody tr").count(),1);
  await click("tool-update-image");
  await visible("#image-tools fieldset:enabled");
  await click("tool-remove-image");
  await visible("#image-list .empty");
  await nav("environments");
  await click("detail");
  await click("tool-open");
  await visible('[data-action="tool-edit"]');
  await shot("files",320);
  await shot("files",1240);
  await click("tool-edit");
  await visible("#environment-tools textarea");
  assert.equal(await el("#environment-tools textarea").inputValue(),"<b>plain text</b>");
  await el("#environment-tools textarea").fill("中文测试");
  await el("#environment-tools button[type=submit]").click();
  await visible('[data-action="tool-edit"]');
  assert.equal(data.get("note.txt").toString(),"中文测试");
  await click("tool-mode");
  await visible('[data-mode="640"]');
  const download=page.waitForEvent("download");
  await click("tool-download");
  const downloaded=await download;
  assert.equal(downloaded.suggestedFilename(),"note.txt");
  assert.equal(await fs.readFile(await downloaded.path(),"utf8"),"中文测试");
  const chooser=page.waitForEvent("filechooser");
  await click("tool-upload");
  await (await chooser).setFiles({name:"binary.dat",mimeType:"application/octet-stream",buffer:Buffer.from([0,255,1])});
  await visible('[data-action="tool-edit"][data-value="binary.dat"]');
  assert.deepEqual(data.get("binary.dat"),Buffer.from([0,255,1]));
  await tab("terminal");
  await el('#environment-tools input').fill("pwd");
  await el("#environment-tools button[type=submit]").click();
  await visible("pre:has-text('literal')");
  assert.equal(await el("#environment-tools pre b").count(),0);
  await shot("terminal",375);
  await tab("backups");
  await visible("#backup-destination");
  await el("#backup-destination").selectOption("remote");
  await el("#backup-hours").fill("24");
  assert.equal(await el("#keep-backups").inputValue(),"0");
  await el("#environment-tools form button[type=submit]").click();
  await visible("#environment-tools small:has-text('下次')");
  await click("tool-backup");
  await visible(".backup-item");
  assert.equal(await el('[data-action="tool-restore"]').count(),0);
  await shot("backup",320);
  await shot("backup",1440);
  await click("close");
  await click("stop");
  await el('button[form="command"]').click();
  await el("dialog").waitFor({state:"hidden"});
  const stop=await agent("lease");
  assert.equal(stop.action,"STOP");
  await agent(`${stop.id}/result`,{success:true,phase:"STOPPED",leaseToken:stop.leaseToken});
  await click("refresh");
  await visible('[data-action="start"]');
  await click("detail");
  await click("tool-open");
  await visible('[data-action="tool-restore"]');
  await shot("restore",320);
  await click("tool-restore");
  await visible(".tool-status:has-text('已恢复数据')");
  await ready();
  await click("tool-drop");
  await visible("#environment-tools p:has-text('暂无备份')");
  assert.equal(await el(".backup-item").count(),0);
  assert.equal(actions.filter(k=>k==="IMAGE_PULL").length,2);
  assert.deepEqual(errors,[]);
  console.log("Tools browser lifecycle passed:",actions.join(", "));
}

(async()=>{
  const browser=await chromium.launch({executablePath:process.env.TEST_CONSOLE_BROWSER,headless:true});
  const page=await browser.newPage();
  try { await run(page); }
  catch (error) {
    if (shots) await page.screenshot({path:path.join(shots,"tools-failure.png")});
    throw error;
  } finally { await browser.close(); }
})().catch(e=>{console.error(e);process.exitCode=1});
