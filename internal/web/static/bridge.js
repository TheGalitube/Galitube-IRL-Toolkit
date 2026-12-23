"use strict";
// Runs as a browser source in OBS. Connects OBS and Streamer.bot to galirl.
const token = location.hash.slice(1);
const obs = window.obsstudio;
const ask = (fn) => new Promise((ok) => (typeof obs[fn] === "function" ? obs[fn](ok) : ok(undefined)));
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// Errors only show during setup, in normal use the source stays empty.
function show(text) {
  const m = document.getElementById("msg");
  m.textContent = text;
  m.hidden = !text;
}

let ws, settings, lastSeen = 0, botReady = false;

async function state() {
  const level = (await ask("getControlLevel")) ?? 0;
  const o = { level, streamerbot: botReady, scene: "", scenes: [], streaming: false };
  if (level >= 1) o.streaming = !!(await ask("getStatus"))?.streaming;
  if (level >= 2) {
    o.scene = (await ask("getCurrentScene"))?.name ?? "";
    o.scenes = (await ask("getScenes")) ?? [];
  }
  return o;
}

let lastState = "";
async function report(force) {
  const o = await state();
  const s = JSON.stringify(o);
  if ((force || s !== lastState) && ws?.readyState === WebSocket.OPEN) {
    lastState = s;
    ws.send(JSON.stringify({ type: "state", obs: o }));
  }
}

// OBS does not report the result, so check whether it worked.
async function until(check) {
  for (let i = 0; i < 40; i++) {
    if (await check()) return;
    await sleep(100);
  }
  throw new Error("no effect in OBS");
}

async function run(m) {
  switch (m.cmd) {
    case "scene":
      obs.setCurrentScene(m.arg);
      return until(async () => (await ask("getCurrentScene"))?.name === m.arg);
    case "start":
      obs.startStreaming();
      return until(async () => (await ask("getStatus"))?.streaming);
    case "stop":
      obs.stopStreaming();
      return until(async () => !(await ask("getStatus"))?.streaming);
  }
  throw new Error("unknown command");
}

async function connect() {
  const obsState = await state();
  ws = new WebSocket(location.origin.replace(/^http/, "ws") + "/api/bridge");
  let retry = 2000;
  ws.onopen = () => {
    lastState = JSON.stringify(obsState);
    ws.send(JSON.stringify({ type: "hello", token, obs: obsState }));
  };
  ws.onmessage = async (e) => {
    lastSeen = Date.now();
    const m = JSON.parse(e.data);
    if (m.type === "settings") {
      show(obsState.level < 5 ? "IRL Bridge: Please set the page permissions in this source's properties to full access." : "");
      const first = !settings;
      settings = m.settings;
      if (first && settings.streamerbot) bot();
    } else if (m.type === "refused") {
      retry = 5000;
      show(m.error === "token" ? "IRL Bridge: The key in the URL is wrong. Please copy the URL from the dashboard again."
        : "IRL Bridge: Another bridge source is already running.");
    } else if (m.type === "cmd") {
      let answer = { type: "result", id: m.id, ok: true };
      try { await run(m); } catch (err) { answer = { type: "result", id: m.id, error: err.message }; }
      await report(true);
      if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(answer));
    } else if (m.type === "event") {
      doAction(m.cmd, m.args);
    }
  };
  const mine = ws;
  ws.onclose = () => { if (ws === mine) { ws = null; setTimeout(connect, retry); } };
}

/* If the server is gone, so is the video. Switch to the BRB scene ourselves. */
let fellBack = false;
setInterval(async () => {
  report();
  if (!settings) return;
  const silent = Date.now() - lastSeen;
  if (silent < 10000) { fellBack = false; return; }
  if (ws?.readyState === WebSocket.OPEN) ws.close(); // stuck connection
  if (fellBack || !settings.auto) return;
  fellBack = true;
  const now = (await ask("getCurrentScene"))?.name;
  if (settings.managed.includes(now) && now !== settings.fallback) obs.setCurrentScene(settings.fallback);
}, 2000);

/* Streamer.bot */
let sb, botId = 0;
async function digest(text) {
  const h = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return btoa(String.fromCharCode(...new Uint8Array(h)));
}
function bot() {
  const c = settings.streamerbot;
  if (!c) return;
  const set = (on) => { if (botReady !== on) { botReady = on; report(true); } };
  try { sb = new WebSocket(c.address); } catch { return setTimeout(bot, 10000); }
  let authId;
  sb.onopen = () => { if (!c.password) set(true); };
  sb.onmessage = async (e) => {
    let m;
    try { m = JSON.parse(e.data); } catch { return; }
    if (m.request === "Hello" && m.authentication && c.password) {
      if (!crypto.subtle) { show("IRL Bridge: The Streamer.bot password only works when the dashboard uses HTTPS."); return; }
      authId = "irl-auth-" + ++botId;
      const a = await digest((await digest(c.password + m.authentication.salt)) + m.authentication.challenge);
      sb.send(JSON.stringify({ request: "Authenticate", id: authId, authentication: a }));
    } else if (authId && m.id === authId) {
      if (m.status === "ok") set(true);
      else show("IRL Bridge: Streamer.bot rejects the password.");
    } else if (m.request === "Hello" && c.password) {
      set(true); // no password is active in Streamer.bot
    }
  };
  sb.onclose = () => { set(false); setTimeout(bot, 5000); };
}
function doAction(name, args) {
  if (sb?.readyState === WebSocket.OPEN) {
    sb.send(JSON.stringify({ request: "DoAction", id: "irl-" + ++botId, action: { name }, args: args ?? {} }));
  }
}

for (const ev of ["obsSceneChanged", "obsSceneListChanged", "obsStreamingStarted", "obsStreamingStopped"]) {
  window.addEventListener(ev, () => report());
}
if (!obs) show("This page belongs in OBS as a browser source.");
else if (!token) show("IRL Bridge: The key is missing from the URL. Please copy the whole URL from the dashboard.");
else connect();
