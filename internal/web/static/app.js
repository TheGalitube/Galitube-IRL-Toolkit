"use strict";
const $ = (id) => document.getElementById(id);
const fmt = (n, d = 1) => n.toLocaleString(undefined, { minimumFractionDigits: d, maximumFractionDigits: d });
const el = (tag, props = {}, ...kids) => {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...kids);
  return e;
};

async function api(path, body) {
  const res = await fetch("/api/" + path, body === undefined ? {} : {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
  });
  const data = await res.json().catch(() => ({}));
  if (res.status === 401 && path !== "login") showLogin();
  if (!res.ok) throw new Error(data.error || "The server did not answer correctly.");
  return data;
}

let noticeTimer;
function notice(text, stay, good) {
  clearTimeout(noticeTimer);
  $("notice").classList.toggle("good", !!good);
  $("notice").textContent = text;
  $("notice").hidden = !text;
  if (text && !stay) noticeTimer = setTimeout(() => notice(""), 6000);
}
const act = (path, body) => api(path, body).catch((e) => notice(e.message));

/* Pages. Each one can load when shown and clean up when left. */
const titles = { live: "Live", history: "History", connect: "Connect", settings: "Settings" };
const onShow = {}, onLeave = {};
let page = "";
function showPage() {
  if ($("main").hidden) return;
  const next = titles[location.hash.slice(1)] ? location.hash.slice(1) : "live";
  if (next === page) return;
  onLeave[page]?.();
  page = next;
  $("main").dataset.page = page;
  $("page-title").textContent = titles[page];
  for (const id of Object.keys(titles)) $(id).hidden = id !== page;
  for (const a of document.querySelectorAll("nav a")) {
    if (a.hash === "#" + page) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  }
  scrollTo(0, 0);
  onShow[page]?.();
}
addEventListener("hashchange", showPage);

/* Login */
let source;
function showLogin() {
  source?.close();
  source = null;
  onLeave[page]?.();
  page = "";
  $("main").hidden = true;
  $("login").hidden = false;
}
$("login").addEventListener("submit", async (e) => {
  e.preventDefault();
  $("login-error").textContent = "";
  try {
    await api("login", { password: $("pw").value });
    $("pw").value = "";
    connect();
  } catch (err) {
    $("login-error").textContent = err.message;
  }
});
$("logout").onclick = async () => { await act("logout", {}); showLogin(); };

/* Live data */
let last = 0, trace = [];
function connect() {
  source?.close();
  $("login").hidden = true;
  $("main").hidden = false;
  showPage();
  source = new EventSource("/api/events");
  source.onmessage = (e) => {
    if (stale) { stale = false; notice(""); }
    last = Date.now();
    render(JSON.parse(e.data));
  };
  // EventSource does not tell the reason. A normal request shows whether the
  // login has expired.
  source.onerror = () => {
    if (source?.readyState === EventSource.CLOSED) {
      source = null;
      setTimeout(() => { if (!source && $("login").hidden) api("streams").then(connect, () => setTimeout(connect, 2000)); }, 1000);
    }
  };
}
let stale = false;
setInterval(() => {
  if (last && !$("main").hidden && Date.now() - last > 5000 && !stale) {
    stale = true;
    notice("No connection to the server. What you see is out of date.", true);
  }
}, 1000);

const words = { live: "Video is stable", weak: "Video is weak", offline: "No video" };

function render(s) {
  const cam = s.cameras.find((c) => c.main);
  const obs = s.obs;
  $("signal").dataset.state = s.state;
  $("rate").textContent = fmt(cam.kbps / 1000);
  $("chip").dataset.state = s.state;
  setText("chip", (obs.streaming ? "On air, " : "") + fmt(cam.kbps / 1000) + " Mbit/s");
  setText("headline", s.state === "offline" && cam.connected && cam.kbps > 0 ? "Video arriving, checking stability" : words[s.state]);
  $("air").replaceChildren(obs.streaming ? el("b", { textContent: "On air" }) : obs.connected ? "Off air" : "OBS is not connected");

  const links = cam.links || [];
  assignSlots(links);
  trace.push({ t: s.time, parts: links.length ? links.map((l) => [slots.get(l.id), l.kbps]) : [[0, cam.kbps]] });
  trace = trace.filter((p) => p.t > s.time - 180);
  now = s.time;
  drawTrace();

  $("legend").replaceChildren(...(links.length > 1 ? links.map((l) => {
    const n = slots.get(l.id), i = el("i");
    i.style.background = linkColor(n);
    return el("div", {}, i, el("dt", { textContent: "Link " + (n + 1) }), el("dd", { textContent: fmt(l.kbps / 1000) }));
  }) : []));
  const on = cam.connected;
  $("facts").replaceChildren(
    fact("Packet loss", on ? fmt(cam.loss, 0) + "%" : "–"),
    fact("Ping", on && cam.rtt ? fmt(cam.rtt, 0) + " ms" : "–"),
    fact("Connected for", on && cam.since ? clock(s.time - Date.parse(cam.since) / 1000) : "–"),
    fact("Input", on ? cam.protocol : "–"));

  renderStart(s, cam);
  renderScenes(s);
  if (document.activeElement !== $("auto") || $("auto").checked !== s.auto) $("auto").checked = s.auto;
  $("cams").hidden = s.cameras.length < 2;
  $("camlist").replaceChildren(...s.cameras.map((c) => el("li", {},
    el("span", { textContent: c.name }), el("b", { textContent: c.connected ? fmt(c.kbps / 1000) + " Mbit/s" : "No video" }))));
  renderTargets(s);
  renderGo(obs);
}
function setText(id, t) { if ($(id).textContent !== t) $(id).textContent = t; }
const fact = (name, value) => el("div", {}, el("dt", { textContent: name }), el("dd", { textContent: value }));
function clock(sec) {
  const n = Math.max(0, Math.round(sec)), two = (v) => String(v).padStart(2, "0");
  return (n >= 3600 ? Math.floor(n / 3600) + ":" + two(Math.floor(n / 60) % 60) : Math.floor(n / 60)) + ":" + two(n % 60);
}

/* The last three minutes. Each link is a layer, so you can see at once
   which connection is carrying the stream. */
const slots = new Map(); // link → fixed slot, so color and number do not jump
function assignSlots(links) {
  for (const id of slots.keys()) if (!links.some((l) => l.id === id)) slots.delete(id);
  for (const l of links) {
    if (slots.has(l.id)) continue;
    let n = 0;
    while ([...slots.values()].includes(n)) n++;
    slots.set(l.id, n);
  }
}
const css = (name) => getComputedStyle(document.documentElement).getPropertyValue(name);
const linkColor = (n) => css("--link-" + (n % 4 + 1));
const LEFT = 34, BOTTOM = 22; // room for the axis labels
let now = 0;

// frame draws grid and labels and returns the scales.
function frame(canvas, top, labels) {
  const box = canvas.getBoundingClientRect(), k = devicePixelRatio || 1;
  if (!box.width) return null; // the page is hidden
  canvas.width = Math.round(box.width * k);
  canvas.height = Math.round(box.height * k);
  const g = canvas.getContext("2d"), w = box.width - LEFT, h = box.height - BOTTOM;
  g.scale(k, k);
  g.font = "12px " + getComputedStyle(document.body).fontFamily;
  g.lineWidth = 1;
  g.strokeStyle = css("--line");
  g.fillStyle = css("--on-var");
  const step = [0.5, 1, 2, 5, 10, 20, 50].find((x) => top / 1000 / x <= 4.5) || 100;
  const y = (v) => h - (v / top) * (h - 8);
  g.textAlign = "right";
  g.textBaseline = "middle";
  for (let v = 0; v * 1000 <= top; v += step) {
    g.beginPath(); g.moveTo(LEFT, Math.round(y(v * 1000)) - 0.5); g.lineTo(LEFT + w, Math.round(y(v * 1000)) - 0.5); g.stroke();
    g.fillText(fmt(v, step < 1 ? 1 : 0), LEFT - 8, Math.max(7, y(v * 1000)));
  }
  g.textBaseline = "bottom";
  labels.forEach((t, i) => {
    g.textAlign = i === 0 ? "left" : i === labels.length - 1 ? "right" : "center";
    g.fillText(t, LEFT + (w * i) / (labels.length - 1), h + BOTTOM);
  });
  return { g, w, h, y };
}

// hover shows a line and the values at the pointer. pick(0..1) returns the
// text and the exact position.
function hover(canvas, pick) {
  const cross = el("div", { className: "cross", hidden: true }), tip = el("div", { className: "tip", hidden: true });
  canvas.after(cross, tip);
  const hide = () => { cross.hidden = tip.hidden = true; };
  canvas.addEventListener("pointerleave", hide);
  canvas.addEventListener("pointercancel", hide);
  for (const ev of ["pointermove", "pointerdown"]) canvas.addEventListener(ev, (e) => {
    const w = canvas.clientWidth - LEFT, hit = pick(Math.min(1, Math.max(0, (e.offsetX - LEFT) / w)));
    if (!hit) return hide();
    cross.hidden = tip.hidden = false;
    tip.textContent = hit.text;
    const x = LEFT + hit.at * w;
    cross.style.left = x + "px";
    tip.style.left = Math.max(0, Math.min(x + 8, canvas.clientWidth - tip.offsetWidth)) + "px";
  });
}
const nearest = (list, t) => list.reduce((a, p) => (Math.abs(p.t - t) < Math.abs(a.t - t) ? p : a), list[0]);
const sum = (p) => p.parts.reduce((a, x) => a + x[1], 0);

function drawTrace() {
  const f = frame($("trace"), Math.max(3000, ...trace.map(sum)) * 1.08, ["3 min ago", "2 min", "1 min", "now"]);
  if (!f) return;
  const { g, w, y } = f, x = (t) => LEFT + w - ((now - t) / 180) * w;
  const order = [...new Set(trace.flatMap((p) => p.parts.map((q) => q[0])))].sort();
  const base = trace.map(() => 0), gap = css("--card");
  g.lineWidth = 2;
  for (const id of order) {
    const low = [...base];
    trace.forEach((p, n) => { base[n] += p.parts.find((q) => q[0] === id)?.[1] || 0; });
    g.beginPath();
    trace.forEach((p, n) => g.lineTo(x(p.t), y(low[n])));
    for (let n = trace.length - 1; n >= 0; n--) g.lineTo(x(trace[n].t), y(base[n]));
    g.fillStyle = linkColor(id);
    g.fill();
    if (id === order[0]) continue;
    g.beginPath(); // a gap keeps the layers apart
    trace.forEach((p, n) => g.lineTo(x(p.t), y(low[n])));
    g.strokeStyle = gap;
    g.stroke();
  }
}
hover($("trace"), (at) => {
  if (!trace.length) return null;
  const p = nearest(trace, now - 180 * (1 - at));
  const rows = p.parts.length > 1 ? p.parts.map(([n, v]) => `\nLink ${n + 1}: ${fmt(v / 1000)}`).join("") : "";
  return { at: 1 - (now - p.t) / 180, text: `${new Date(p.t * 1000).toLocaleTimeString()}\n${fmt(sum(p) / 1000)} Mbit/s${rows}` };
});
addEventListener("resize", drawTrace);
onShow.live = drawTrace;

/* Getting started: shown until everything worked once. */
function renderStart(s, cam) {
  if (localStorage.started) return;
  const missing = [s.scenes.live, s.scenes.weak, s.scenes.offline].filter((n) => !(s.obs.scenes || []).includes(n));
  const steps = [
    ["Send video from your phone", cam.connected, "connect"],
    ["Add the bridge to OBS as a browser source", s.obs.connected, "connect"],
    ["Create these scenes in OBS: " + (missing.join(", ") || "done"), s.obs.connected && !missing.length, "connect"],
    ["Add the camera to OBS as a media source", cam.readers > 0, "connect"],
    ["Enter a stream key for multistream (optional)", s.targets.some((t) => t.state !== "off"), "settings"],
  ];
  if (steps.slice(0, 4).every((x) => x[1])) { localStorage.started = 1; $("start").hidden = true; return; }
  const key = JSON.stringify(steps);
  if ($("steps").dataset.key === key) return;
  $("steps").dataset.key = key;
  $("steps").replaceChildren(...steps.map(([text, ok, where]) => {
    if (ok) return el("li", { className: "ok" }, text.replace(/: done$/, ""), el("small", { textContent: " Done" }));
    const b = el("button", { type: "button", className: "text", textContent: text });
    b.onclick = () => { location.hash = where; };
    return el("li", {}, b);
  }));
  $("start").hidden = false;
}
$("start-done").onclick = () => { localStorage.started = 1; $("start").hidden = true; };

/* Scenes */
let sceneKey = "";
function renderScenes(s) {
  const managed = [s.scenes.live, s.scenes.weak, s.scenes.offline];
  const extra = (s.obs.scenes || []).filter((n) => !managed.includes(n));
  const names = s.obs.connected ? [...managed, ...extra] : managed;
  const key = JSON.stringify([names, s.obs.scenes, s.obs.scene, s.obs.connected]);
  if (key === sceneKey) return;
  sceneKey = key;
  const focus = document.activeElement?.dataset?.scene;
  $("scenes").replaceChildren(...names.map((n) => {
    const missing = s.obs.connected && !s.obs.scenes.includes(n);
    const b = el("button", { type: "button", disabled: !s.obs.connected || missing, onclick: () => act("scene", { scene: n }) }, n);
    if (missing) b.append(el("small", { textContent: " missing in OBS" }));
    b.dataset.scene = n;
    b.setAttribute("aria-pressed", n === s.obs.scene);
    return b;
  }));
  if (focus) [...$("scenes").children].find((b) => b.dataset.scene === focus)?.focus();
}
$("auto").onchange = (e) => act("auto", { on: e.target.checked });

/* Targets */
function renderTargets(s) {
  const box = $("targets");
  if (!s.targets.length) { box.textContent = "No targets yet. Add Twitch, YouTube or Kick under Settings."; return; }
  if (box.children.length !== s.targets.length) {
    box.replaceChildren(...s.targets.map((t) => {
      const input = el("input", { type: "checkbox" });
      input.setAttribute("role", "switch");
      input.onchange = async () => {
        const on = input.checked;
        try { await api("target", { name: t.name, on }); } catch (e) { input.checked = !on; notice(e.message); }
      };
      return el("label", { className: "switch" }, el("span", {}, t.name, el("small")), input);
    }));
  }
  s.targets.forEach((t, i) => {
    const row = box.children[i], note = row.querySelector("small");
    row.querySelector("input").checked = t.enabled;
    note.textContent = { off: "Off", waiting: "Ready, waiting for OBS", connecting: "Connecting", sending: fmt(t.kbps / 1000) + " Mbit/s", failed: "Failed: " + t.error }[t.state];
    note.className = t.state === "failed" ? "bad" : "";
  });
}

/* Start and stop: press and hold, so a pocket cannot trigger anything. */
let onAir = false, holdTimer, sceneNames = [];
function renderGo(obs) {
  onAir = obs.streaming;
  sceneNames = obs.scenes || [];
  const b = $("go"), ok = obs.connected && obs.level >= 5;
  b.disabled = !ok;
  b.classList.toggle("on", ok && onAir);
  if (b.classList.contains("busy")) return;
  setText("go-text", !obs.connected ? "OBS is not connected" : !ok ? "Bridge needs full access in OBS"
    : onAir ? "Hold to end stream" : "Hold to go live");
}
function press() {
  const b = $("go");
  if (b.disabled || holdTimer) return;
  b.classList.add("busy");
  holdTimer = setTimeout(() => { release(); navigator.vibrate?.(60); act("stream", { on: !onAir }); }, 1200);
}
function release() { clearTimeout(holdTimer); holdTimer = 0; $("go").classList.remove("busy"); }
const go = $("go");
go.addEventListener("pointerdown", (e) => { if (e.button === 0) press(); });
for (const ev of ["pointerup", "pointerleave", "pointercancel", "blur"]) go.addEventListener(ev, release);
go.addEventListener("keydown", (e) => { if ((e.key === " " || e.key === "Enter") && !e.repeat) { e.preventDefault(); press(); } });
go.addEventListener("keyup", release);
go.addEventListener("contextmenu", (e) => e.preventDefault());

/* Past streams */
onShow.history = async () => {
  const list = await act("streams");
  if (!list) return;
  if (!list.length) { $("streams").replaceChildren(el("p", { className: "card", textContent: "After your first stream you can see here how stable it was." })); return; }
  $("streams").replaceChildren(...list.map((s) => {
    const min = Math.max(1, Math.round(s.seconds / 60));
    const len = min < 60 ? min + " min" : Math.floor(min / 60) + " h " + (min % 60) + " min";
    const b = el("button", { type: "button", className: "past" },
      new Date(s.start * 1000).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" }),
      el("small", { textContent: `${len}, average ${fmt(s.avg_kbps / 1000)} Mbit/s, ${s.outages} ${s.outages === 1 ? "outage" : "outages"}${s.finished ? "" : ", still running"}` }));
    b.setAttribute("aria-expanded", "false");
    b.onclick = () => showStream(s.id, b);
    return el("div", { className: "card" }, b);
  }));
};
async function showStream(id, b) {
  if (b.nextSibling) { b.nextSibling.remove(); b.setAttribute("aria-expanded", "false"); return; }
  const d = await act("streams/" + id);
  if (!d?.points?.length || b.nextSibling) return;
  const c = el("canvas"), pts = d.points;
  c.setAttribute("role", "img");
  c.setAttribute("aria-label", "Bitrate over time");
  b.after(el("div", { className: "plot" }, c));
  b.setAttribute("aria-expanded", "true");
  const t0 = pts[0].t, span = Math.max(1, pts[pts.length - 1].t - t0);
  const time = (t) => new Date(t * 1000).toLocaleTimeString(undefined, { timeStyle: "short" });
  const f = frame(c, Math.max(1000, ...pts.map((p) => p.k)) * 1.05, [time(t0), time(t0 + span)]);
  if (!f) return;
  const { g, w, h, y } = f, x = (t) => LEFT + ((t - t0) / span) * w;
  const color = { live: css("--link-1"), weak: css("--weak"), offline: css("--error") };
  pts.forEach((p, i) => {
    const off = p.s === "offline", top = off ? h - 6 : y(p.k);
    g.fillStyle = color[p.s] || color.live;
    g.fillRect(x(p.t), top, Math.max(1, x(pts[i + 1]?.t ?? p.t) - x(p.t) + 0.5), h - top);
  });
  hover(c, (at) => {
    const p = nearest(pts, t0 + at * span);
    return { at: (p.t - t0) / span, text: `${time(p.t)}\n${p.s === "offline" ? "No video" : `${fmt(p.k / 1000)} Mbit/s${p.s === "weak" ? ", weak" : ""}\n${fmt(p.l)}% loss`}` };
  });
}

/* Setup */
onLeave.connect = () => $("guides").replaceChildren(); // do not keep keys around
onShow.connect = async () => {
  const list = await act("setup");
  if (!list || page !== "connect") return;
  $("guides").replaceChildren(...list.map((g) => el("section", { className: "card" }, el("h2", { textContent: g.title }), ...g.items.map((i) => {
    const b = el("button", { type: "button", className: "tonal", textContent: "Copy" });
    const code = el("code", { textContent: i.value });
    b.setAttribute("aria-label", "Copy " + i.label);
    b.onclick = async () => {
      try { await navigator.clipboard.writeText(i.value); b.textContent = "Copied"; }
      catch { getSelection().selectAllChildren(code); b.textContent = "Selected"; } // there is no clipboard without HTTPS
      setTimeout(() => { b.textContent = "Copy"; }, 1500);
    };
    return el("div", { className: "copy" }, el("small", { textContent: i.label }), code, b);
  }))));
};

api("streams").then(connect, () => { if ($("login").hidden) { notice("The server is not reachable.", true); $("main").hidden = false; showPage(); setTimeout(() => location.reload(), 5000); } });
