"use strict";
/* Settings form. Secrets are never sent to the browser: the server only says
   whether one is set. An untouched secret field keeps the saved value. */
let settings;

const trim = (n) => Math.round(n * 1000) / 1000;
function field(obj, key, label, opt = {}) {
  const input = el("input", { type: opt.type || "text", value: opt.type === "number" ? trim(obj[key]) : obj[key] ?? "", spellcheck: false });
  if (opt.type === "number") Object.assign(input, { min: opt.min ?? 0, step: opt.step || "any", required: true, inputMode: "decimal" });
  if (opt.placeholder) input.placeholder = opt.placeholder;
  if (opt.required) input.required = true;
  if (opt.list) input.setAttribute("list", opt.list);
  input.oninput = () => { obj[key] = opt.type === "number" ? input.valueAsNumber : input.value; opt.changed?.(); };
  return el("label", { className: "field" }, el("span", { textContent: label }), input, ...(opt.hint ? [el("small", { textContent: opt.hint })] : []));
}
function secret(obj, key, set, label, hint) {
  const input = el("input", { type: "password", autocomplete: "new-password", placeholder: set ? "Saved. Type to replace it" : "" });
  input.oninput = () => { if (input.value) obj[key] = input.value; else delete obj[key]; };
  const box = el("div", {}, el("label", { className: "field" }, el("span", { textContent: label }), input, ...(hint ? [el("small", { textContent: hint })] : [])));
  if (set) {
    const b = el("button", { type: "button", className: "text", textContent: "Remove saved value" });
    b.setAttribute("aria-label", "Remove saved value: " + label);
    b.onclick = () => { obj[key] = ""; input.value = ""; input.placeholder = "Will be removed when you save"; b.remove(); };
    box.append(b);
  }
  return box;
}
function check(obj, key, label, hint) {
  const input = el("input", { type: "checkbox", checked: !!obj[key] });
  input.setAttribute("role", "switch");
  input.onchange = () => { obj[key] = input.checked; };
  return el("label", { className: "switch" }, el("span", {}, label, ...(hint ? [el("small", { textContent: hint })] : [])), input);
}
const button = (text, onclick, className = "tonal") => el("button", { type: "button", className, textContent: text, onclick });
const card = (title, ...kids) => el("section", { className: "card" }, el("h2", { textContent: title }), ...kids);
const pair = (...kids) => el("div", { className: "pair" }, ...kids);

function draw() {
  const s = settings, sw = s.switcher;
  const num = (key, label, opt) => field(sw, key, label, { type: "number", ...opt });
  const scene = (key, label) => field(sw, key, label, { list: "scene-names", required: true });

  const main = el("select");
  const drawMain = () => {
    main.replaceChildren(...s.cameras.map((c, i) => el("option", { value: i, textContent: c.name || "New camera", selected: c === mainCam })));
  };
  let mainCam = s.cameras.find((c) => c.name === sw.camera) || s.cameras[0];
  const syncMain = () => { sw.camera = mainCam.name; drawMain(); };
  main.onchange = () => { mainCam = s.cameras[main.value]; sw.camera = mainCam.name; };
  drawMain();

  $("settings-form").replaceChildren(
    el("datalist", { id: "scene-names" }, ...sceneNames.map((n) => el("option", { value: n }))),
    el("div", { className: "flow" },
      card("Multistream",
        ...s.targets.map((t) => el("div", { className: "item" },
          pair(field(t, "name", "Name", { required: true }), field(t, "url", "Server URL", { required: true })),
          ...(t.url.includes("YOUR-KICK-ADDRESS") ? [el("small", { textContent: "Replace the server URL with the stream URL from your Kick dashboard." })] : []),
          secret(t, "key", t.key_set, "Stream key"),
          button("Remove " + (t.name || "target"), () => { s.targets = s.targets.filter((x) => x !== t); draw(); }, "text"))),
        button("Add target", () => { s.targets.push({ was: "", name: "", url: "", key_set: false }); draw(); })),
      card("Cameras",
        ...s.cameras.map((c) => el("div", { className: "item" },
          field(c, "name", "Name", { required: true, changed: syncMain }),
          field(c, "passphrase", "Passphrase", { hint: "Optional, 10 to 79 characters. Encrypts the video. Enter it in the phone app and in OBS as well." }),
          ...(c.was ? [check(c, "new_keys", "Create new keys", "If someone has seen the old ones. You then need to copy the addresses again.")] : []),
          ...(s.cameras.length > 1 ? [button("Remove " + (c.name || "camera"), () => {
            s.cameras = s.cameras.filter((x) => x !== c);
            if (c === mainCam) sw.camera = s.cameras[0].name;
            draw();
          }, "text")] : []))),
        button("Add camera", () => { s.cameras.push({ was: "", name: "", passphrase: "" }); draw(); })),
      card("Automatic scenes",
        el("label", { className: "field" }, el("span", { textContent: "Camera that controls the scenes" }), main),
        pair(scene("scene_live", "Scene when stable"), scene("scene_weak", "Scene when weak"), scene("scene_offline", "Scene without video")),
        pair(num("live_kbps", "Stable above (kbit/s)"), num("weak_kbps", "Weak below (kbit/s)")),
        pair(num("live_loss", "Stable below (% loss)"), num("weak_loss", "Weak from (% loss)")),
        pair(num("live_after", "Stable after (s)"), num("weak_after", "Weak after (s)"), num("offline_after", "No video after (s)"))),
      card("Streamer.bot",
        check(s.streamerbot, "enabled", "Use Streamer.bot", "Chat commands and voice alerts"),
        field(s.streamerbot, "address", "Address on the OBS PC"),
        secret(s.streamerbot, "password", s.streamerbot.password_set, "Password", "Only if you set one in Streamer.bot")),
      card("Discord alerts",
        secret(s, "discord", s.discord_set, "Webhook URL", "In Discord: channel settings, Integrations, Webhooks")),
      card("Addresses and server",
        field(s, "media_host", "Address for phone and OBS", { hint: "The public IP or domain your phone can reach", placeholder: "irl.example.com" }),
        field(s, "public_url", "Dashboard address", { hint: "For example the one from Tailscale", placeholder: "https://pi.your-net.ts.net" }),
        field(s, "domain", "Own domain with HTTPS", { hint: "Needs TCP port 443. By entering a domain you accept the terms of Let's Encrypt.", placeholder: "irl.example.com" }),
        check(s, "public_http", "Allow access from the internet without HTTPS", "Your password and keys are then sent unencrypted. Tailscale or an own domain is safer."),
        pair(field(s, "latency", "Buffer (seconds)", { type: "number", min: 0.1, hint: "More is smoother but adds delay" }),
          field(s, "keep_days", "Keep stream history (days)", { type: "number", min: 1, step: 1 }))),
    ),
    el("div", { className: "savebar" }, el("button", { className: "filled", textContent: "Save settings" })),
  );
}

let dirty = false; // keep unsaved changes when switching pages
async function openSettings() {
  if (dirty) return;
  const s = await act("settings");
  if (s) { settings = s; draw(); }
}
onShow.settings = openSettings;
for (const ev of ["input", "change", "click"]) $("settings-form").addEventListener(ev, (e) => { if (ev !== "click" || e.target.type === "button") dirty = true; });

const mayRestart = () => !onAir || confirm("You are on air. Saving restarts the server and interrupts your stream for a few seconds. Save anyway?");
async function save(form, path, body, text) {
  const b = form.querySelector("button:not([type=button])");
  if (b.disabled || !mayRestart()) return false;
  b.disabled = true;
  try { await api(path, body); } catch (e) { b.disabled = false; notice(e.message, true); return false; }
  await new Promise((r) => setTimeout(r, 1500)); // the server restarts now
  b.disabled = false;
  notice(text, false, true);
  return true;
}
$("settings-form").onsubmit = async (e) => {
  e.preventDefault();
  if (await save(e.target, "settings", settings, "Settings saved.")) { dirty = false; openSettings(); }
};
$("password-form").onsubmit = async (e) => {
  e.preventDefault();
  const f = e.target;
  if (await save(f, "password", { old: f.elements.old.value, new: f.elements.new.value }, "Password changed. Other devices are logged out.")) f.reset();
};
if (page === "settings") openSettings(); // app.js may have shown the page already
