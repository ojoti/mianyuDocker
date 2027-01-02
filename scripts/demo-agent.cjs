// Fixed-origin simulator. Never fetch images, execute workloads or access Docker.
"use strict";
const {setTimeout: delay} = require("node:timers/promises");
const id = "demo-simulated";
const local = process.env.MIANYU_DEMO_LOOPBACK === "1" ? require("./demo-loopback.cjs") : null;
const origin = local ? "http://127.0.0.1:18082" : "http://control-plane:8080";
async function post(path, data = {}) {
  const res = await fetch(`${origin}/internal/v1/agents/${path}`, {
    method: "POST",
    headers: {"Content-Type":"application/json", Authorization:`Bearer ${process.env.DEMO_TOKEN}`},
    body: JSON.stringify(data), redirect:"error", signal:AbortSignal.timeout(5000)
  });
  if (!res.ok) throw new Error(`API ${res.status}`);
  if (res.status !== 204) return res.json();
}
async function loop() {
  let next = 0;
  for (;;) {
    try {
      if (!next) {
        await post("register", {id,name:"Demo - simulated",dockerVersion:"simulated",
          capacity:{cpuMilli:4000,memoryMiB:8192}});
      }
      if (Date.now() >= next) {
        await post(`${id}/heartbeat`, {status:"ONLINE"});
        next = Date.now() + 10000;
        if (local) {
          const samples = local.samples(await post(`${id}/targets`));
          if (samples.length) await post(`${id}/samples`, samples);
        }
      }
      const task = await post(`${id}/tasks/lease`);
      if (task) {
        const result = {leaseToken:task.leaseToken,success:true,phase:task.desiredState};
        if (task.action === "TOOL" || task.initialRestore) {
          result.success = false;
          result.cleaned = task.action === "CREATE";
          result.error = {code:"CAPABILITY_UNSUPPORTED",message:"Not available in the simulated demo"};
        } else if (local) {
          try {
            Object.assign(result, await local.handle(task));
          } catch {
            result.success = false;
            result.cleaned = task.action === "CREATE";
            result.error = {code:"RUNTIME_ERROR",message:"Local demo listener unavailable",retryable:true};
          }
        } else if (task.action === "LOGS") {
          result.logs = ["[DEMO] Simulated environment. No real workload was started."];
        }
        await post(`${id}/tasks/${encodeURIComponent(task.id)}/result`, result);
      }
    } catch {
      next = 0;
      await delay(1500);
    }
    await delay(750);
  }
}
loop();
