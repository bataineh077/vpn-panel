// ---- helpers ----
const $app = document.getElementById("app");
const SVG = "http://www.w3.org/2000/svg";

function put(el, attrs, kids) {
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === false || v === null || v === undefined) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "value" || k === "checked") el[k] = v;
    else if (k === "width%") el.style.width = v + "%";
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of kids.flat(3)) if (c !== null && c !== undefined && c !== false) el.append(c);
  return el;
}
// All text goes through append(), never innerHTML, so names cannot inject HTML.
const h = (tag, attrs, ...kids) => put(document.createElement(tag), attrs, kids);
const s = (tag, attrs, ...kids) => put(document.createElementNS(SVG, tag), attrs, kids);

function toast(text, bad) {
  const t = h("div", { class: bad ? "toast bad" : "toast" }, text);
  document.getElementById("toasts").append(t);
  setTimeout(() => t.remove(), bad ? 7000 : 3000);
}

async function api(method, path, body) {
  let r;
  try {
    r = await fetch("/api/" + path, { method, headers: body ? { "Content-Type": "application/json" } : {}, body: body && JSON.stringify(body) });
  } catch {
    throw new Error("The panel cannot be reached. Check your connection.");
  }
  const data = await r.json().catch(() => ({}));
  if (r.status === 401) { showLogin(); throw new SignedOut(); }
  if (!r.ok) throw new Error(sentence(data.error || "Something went wrong (" + r.status + ")"));
  return data;
}
class SignedOut extends Error {}
const sentence = (t) => t.charAt(0).toUpperCase() + t.slice(1) + (/[.!?]$/.test(t) ? "" : ".");
const fail = (e) => { if (!(e instanceof SignedOut)) toast(e.message, true); };

// Runs an action for a button: blocks double clicks and reports errors.
const act = (fn) => async (ev) => {
  const b = ev.currentTarget;
  b.disabled = true;
  try { await fn(ev); } catch (e) { fail(e); } finally { b.disabled = false; }
};

function scaled(v, units, base) {
  let i = 0;
  while (v >= base && i < units.length - 1) { v /= base; i++; }
  return (i === 0 || v >= 100 ? Math.round(v) : v.toFixed(1).replace(/\.0$/, "")) + " " + units[i];
}
const bytes = (v) => scaled(v, ["B", "KB", "MB", "GB", "TB"], 1000);
const mem = (v) => scaled(v, ["B", "KB", "MB", "GB", "TB"], 1024);
const bits = (v) => scaled(v / 1000, ["Kbit/s", "Mbit/s", "Gbit/s"], 1000);
const count = (v) => Math.round(v).toLocaleString("en-US");
const pct = (v) => Math.round(v) + "%";
const date = (t) => new Date(t * 1000).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
const dateTime = (t) => new Date(t * 1000).toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
function span(sec) {
  if (sec < 60) return Math.max(0, Math.round(sec)) + " s";
  if (sec < 3600) return Math.floor(sec / 60) + " min";
  if (sec < 86400) return Math.floor(sec / 3600) + " h";
  const d = Math.floor(sec / 86400);
  return d + (d === 1 ? " day" : " days");
}
const ago = (t) => span(Date.now() / 1000 - t) + " ago";

async function copy(text) {
  await navigator.clipboard.writeText(text);
  toast("Copied");
}

function dialog(title, ...kids) {
  const d = h("dialog", { "aria-label": title }, h("div", { class: "dlg" }, h("h2", {}, title), kids));
  d.addEventListener("close", () => d.remove());
  d.addEventListener("click", (e) => { if (e.target === d) d.close(); });
  document.body.append(d);
  d.showModal();
  return d;
}
const closeRow = (...extra) => h("div", { class: "row end" }, extra, h("button", { type: "button", onclick: (e) => e.currentTarget.closest("dialog").close() }, "Close"));

function confirmBox(title, text, button, fn) {
  const d = dialog(title, h("p", {}, text), h("div", { class: "row end" },
    h("button", { type: "button", onclick: () => d.close() }, "Cancel"),
    h("button", { type: "button", class: "danger", onclick: act(async () => { await fn(); d.close(); }) }, button)));
}

const field = (label, input, hint) => h("label", { class: "field" }, label, input, hint && h("small", {}, hint));
function toggle(label, hint, checked, onchange) {
  return h("label", { class: "switch" }, h("input", { type: "checkbox", role: "switch", checked, onchange }), h("span", {}, h("b", {}, label), hint && h("span", { class: "hint" }, hint)));
}
const dot = (kind, text) => h("span", { class: "state" }, h("i", { class: "dot " + kind }), text);
const meter = (p) => h("div", { class: "meter" + (p >= 95 ? " bad" : p >= 80 ? " warn" : "") }, h("i", { "width%": Math.min(100, Math.max(0, p)) }));
const tile = (label, value, sub, m) => h("div", { class: "tile" }, h("div", { class: "muted small" }, label), h("div", { class: "value" }, value), sub && h("div", { class: "muted small" }, sub), m !== undefined && meter(m));

// ---- charts ----
function niceMax(v) {
  if (v <= 0) return 1;
  const e = 10 ** Math.floor(Math.log10(v));
  return [1, 2, 2.5, 5, 10].map((m) => m * e).find((m) => m >= v);
}

// lines draws one or two series over time with a crosshair and a table view.
function lines(points, series, fmt, fixedMax) {
  const box = h("div", { class: "chart" });
  if (points.length < 2) return h("div", { class: "empty" }, "Collecting data. The chart appears after a few minutes.");
  const H = 200, L = 74, R = 10, T = 10, B = 24;
  const draw = () => {
    const W = Math.max(280, box.clientWidth);
    const max = fixedMax || niceMax(Math.max(...points.flatMap((p) => series.map((q) => p[q.key]))));
    const t0 = points[0].t, t1 = points.at(-1).t;
    const x = (t) => L + ((t - t0) / (t1 - t0)) * (W - L - R);
    const y = (v) => T + (1 - Math.min(v, max) / max) * (H - T - B);
    // A long pause in the data (server off) breaks the line.
    const steps = points.slice(1).map((p, i) => p.t - points[i].t).sort((a, b) => a - b);
    const gap = steps[steps.length >> 1] * 3;
    const path = (key) => points.map((p, i) => (i === 0 || p.t - points[i - 1].t > gap ? "M" : "L") + x(p.t).toFixed(1) + " " + y(p[key]).toFixed(1)).join("");
    const ticks = [0, 0.5, 1].map((f) => f * max);
    const times = [0.02, 0.5, 0.98].map((f) => t0 + f * (t1 - t0));
    const timeText = (t) => new Date(t * 1000).toLocaleString(undefined, t1 - t0 > 90000 ? { month: "short", day: "numeric" } : { hour: "2-digit", minute: "2-digit" });
    const cross = s("g", { visibility: "hidden" }, s("line", { class: "cross", y1: T, y2: H - B }), series.map((_, i) => s("circle", { class: "p" + (i + 1), r: 5 })));
    const tip = h("div", { class: "tip", hidden: true });
    const svg = s("svg", { viewBox: `0 0 ${W} ${H}`, tabindex: 0, role: "img", "aria-label": series.map((q) => q.name).join(" and ") + " over time. The table below has the values." },
      ticks.map((v) => [s("line", { class: v ? "grid-line" : "axis-line", x1: L, x2: W - R, y1: y(v), y2: y(v) }), s("text", { x: L - 8, y: y(v) + 4, "text-anchor": "end" }, fmt(v))]),
      times.map((t, i) => s("text", { x: x(t), y: H - 6, "text-anchor": ["start", "middle", "end"][i] }, timeText(t))),
      series.map((q, i) => s("path", { class: "line l" + (i + 1), d: path(q.key) })), cross);
    let at = points.length - 1;
    const show = (i) => {
      at = Math.min(points.length - 1, Math.max(0, i));
      const p = points[at], px = x(p.t);
      cross.setAttribute("visibility", "visible");
      cross.firstChild.setAttribute("x1", px); cross.firstChild.setAttribute("x2", px);
      series.forEach((q, j) => { const c = cross.children[j + 1]; c.setAttribute("cx", px); c.setAttribute("cy", y(p[q.key])); });
      tip.replaceChildren(h("div", { class: "muted" }, dateTime(p.t)), ...series.map((q, j) => h("div", {}, h("i", { class: "key k" + (j + 1) }), h("b", {}, fmt(p[q.key])), " " + q.name)));
      tip.hidden = false;
      const left = px + 12 + tip.offsetWidth > W ? px - 12 - tip.offsetWidth : px + 12;
      tip.style.left = Math.max(0, left) + "px";
    };
    const hide = () => { cross.setAttribute("visibility", "hidden"); tip.hidden = true; };
    svg.addEventListener("pointermove", (e) => {
      const r = svg.getBoundingClientRect(), t = t0 + (((e.clientX - r.left) * W / r.width - L) / (W - L - R)) * (t1 - t0);
      let best = 0;
      points.forEach((p, i) => { if (Math.abs(p.t - t) < Math.abs(points[best].t - t)) best = i; });
      show(best);
    });
    svg.addEventListener("pointerleave", hide);
    svg.addEventListener("focus", () => show(at));
    svg.addEventListener("blur", hide);
    svg.addEventListener("keydown", (e) => { const d = { ArrowLeft: -1, ArrowRight: 1 }[e.key]; if (d) { e.preventDefault(); show(at + d); } });
    box.replaceChildren(svg, tip);
  };
  let width = 0;
  new ResizeObserver(() => { if (box.clientWidth && box.clientWidth !== width) { width = box.clientWidth; draw(); } }).observe(box);
  const legend = series.length > 1 && h("div", { class: "legend" }, series.map((q, i) => h("span", {}, h("i", { class: "key k" + (i + 1) }), q.name)));
  return h("div", {}, legend, box, tableView(["Time", ...series.map((q) => q.name)], () => points.slice().reverse().map((p) => [dateTime(p.t), ...series.map((q) => fmt(p[q.key]))])));
}

function tableView(head, rows) {
  const box = h("div", { class: "box" });
  return h("details", { class: "table", ontoggle: (e) => {
    if (e.currentTarget.open) box.replaceChildren(h("table", {}, h("thead", {}, h("tr", {}, head.map((t, i) => h("th", { class: i && "r" }, t)))), h("tbody", {}, rows().map((r) => h("tr", {}, r.map((c, i) => h("td", { class: i ? "r num" : "num" }, c)))))));
  } }, h("summary", {}, "Show as table"), box);
}

// dayBars shows the last 30 days of traffic, one bar per day.
function dayBars(days, end = 0) {
  const box = h("div", { class: "chart" });
  const day = (i) => new Date((end ? end * 1000 : Date.now()) - (days.length - 1 - i) * 86400000).toLocaleDateString(undefined, { month: "short", day: "numeric" });
  const total = days.map((d) => d[0] + d[1]);
  if (!total.some(Boolean)) return h("div", { class: "empty" }, "No traffic in the last 30 days.");
  const H = 160, L = 64, T = 10, B = 22;
  const draw = () => {
    const W = Math.max(260, box.clientWidth), max = niceMax(Math.max(...total)), slot = (W - L) / days.length, w = Math.min(24, slot - 2);
    const y = (v) => T + (1 - v / max) * (H - T - B);
    const tip = h("div", { class: "tip", hidden: true });
    const show = (i, bar) => {
      bar && bar.classList.add("on");
      tip.replaceChildren(h("b", {}, bytes(total[i])), h("div", { class: "muted" }, day(i)), h("div", { class: "muted" }, "Down " + bytes(days[i][0]) + ", up " + bytes(days[i][1])));
      tip.hidden = false;
      const c = L + slot * (i + 0.5);
      tip.style.left = Math.max(0, c + 10 + tip.offsetWidth > W ? c - 10 - tip.offsetWidth : c + 10) + "px";
    };
    const svg = s("svg", { viewBox: `0 0 ${W} ${H}`, role: "img", "aria-label": "Traffic per day. The table below has the values." },
      [0, max / 2, max].map((v) => [s("line", { class: v ? "grid-line" : "axis-line", x1: L, x2: W, y1: y(v), y2: y(v) }), s("text", { x: L - 8, y: y(v) + 4, "text-anchor": "end" }, bytes(v))]),
      s("text", { x: L, y: H - 4 }, day(0)), s("text", { x: W, y: H - 4, "text-anchor": "end" }, end ? day(days.length - 1) : "Today"),
      total.map((v, i) => {
        const x0 = L + slot * i + (slot - w) / 2, y0 = y(v), b = H - B, r = Math.min(4, w / 2, b - y0);
        const bar = v > 0 && s("path", { class: "bar", d: `M${x0} ${b}V${y0 + r}Q${x0} ${y0} ${x0 + r} ${y0}H${x0 + w - r}Q${x0 + w} ${y0} ${x0 + w} ${y0 + r}V${b}Z` });
        return [bar, s("rect", { x: L + slot * i, y: T, width: slot, height: H - T - B, fill: "transparent", onpointerenter: () => show(i, bar), onpointerleave: () => { bar && bar.classList.remove("on"); tip.hidden = true; } })];
      }));
    svg.style.height = H + "px";
    box.replaceChildren(svg, tip);
  };
  let width = 0;
  new ResizeObserver(() => { if (box.clientWidth && box.clientWidth !== width) { width = box.clientWidth; draw(); } }).observe(box);
  return h("div", {}, box, tableView(["Day", "Down", "Up"], () => days.map((d, i) => [day(i), bytes(d[0]), bytes(d[1])]).reverse()));
}

// ---- sign in ----
function showLogin() {
  stopPage();
  if (document.querySelector(".login")) return;
  document.querySelectorAll("dialog").forEach((d) => d.close());
  const user = h("input", { name: "username", autocomplete: "username", value: "admin", required: true, autocapitalize: "none" });
  const pass = h("input", { name: "password", type: "password", autocomplete: "current-password", required: true });
  const err = h("p", { class: "err", role: "alert" });
  const btn = h("button", { class: "primary" }, "Sign in");
  $app.replaceChildren(h("div", { class: "login" }, h("form", { onsubmit: async (e) => {
    e.preventDefault();
    btn.disabled = true; err.textContent = "";
    try {
      await api("POST", "login", { username: user.value.trim(), password: pass.value });
      showFrame();
    } catch (x) { err.textContent = x.message; pass.select(); }
    btn.disabled = false;
  } }, h("img", { src: "icon.svg", alt: "" }), h("h1", {}, "Sign in to your VPN panel"), field("User name", user), field("Password", pass), err, btn,
    h("p", { class: "hint" }, "Forgot the password? Run “vpn-panel reset-password” on the server."))));
  pass.focus();
}

// ---- frame and pages ----
const icon = (d) => s("svg", { viewBox: "0 0 24 24", fill: "none", stroke: "currentColor", "stroke-width": 1.8, "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true" }, d.map((p) => s("path", { d: p })));
const pages = {
  overview: ["Overview", ["M4 13h6V4H4z", "M14 20h6v-9h-6z", "M4 20h6v-3H4z", "M14 7h6V4h-6z"], pageOverview],
  users: ["VPN users", ["M9 11a3.500 3.500 0 1 0 0-7 3.500 3.500 0 0 0 0 7z", "M3 20c0-3.300 2.700-5.500 6-5.500s6 2.200 6 5.500", "M16 4.500a3.500 3.500 0 0 1 0 6.200", "M18 15c1.900.8 3 2.600 3 5"], pageUsers],
  proxy: ["Telegram", ["M21 4 3 11l6 2.500L18 7l-6.500 7.500L18 20z"], pageProxy],
  whatsapp: ["WhatsApp", ["M21 11.5a8.5 8.5 0 0 1-12.5 7.5L3 21l2-6.5A8.5 8.5 0 1 1 21 11.5z", "M9 8c.5 4 2.5 6 6 7"], pageWhatsApp],
  l2tp: ["Home LAN (L2TP)", ["M3 10l9-7 9 7v11H3z", "M9 21v-7h6v7"], pageL2TP],
  adblock: ["Ad block", ["M12 3l8 3v5.500c0 4.800-3.400 8.200-8 9.500-4.600-1.300-8-4.700-8-9.500V6z", "M9 9l6 6", "M15 9l-6 6"], pageAdblock],
  server: ["Server", ["M4 4h16v7H4z", "M4 13h16v7H4z", "M8 7.500h.01", "M8 16.500h.01"], pageServer],
  settings: ["Settings", ["M4 7h9", "M17 7h3", "M15 9.200a2.200 2.200 0 1 0 0-4.400 2.200 2.200 0 0 0 0 4.400z", "M4 17h3", "M11 17h9", "M9 19.200a2.200 2.200 0 1 0 0-4.400 2.200 2.200 0 0 0 0 4.400z"], pageSettings],
};
let timer = 0, turn = 0;
function stopPage() { clearInterval(timer); timer = 0; turn++; }

// every loads data now and every five seconds, while the page is visible.
function every(load, draw) {
  const mine = turn;
  let busy = false;
  const go = async () => {
    if (busy || document.hidden) return;
    busy = true;
    try { const d = await load(); if (mine === turn) draw(d); } catch (e) { if (mine === turn) offline(e); } finally { busy = false; }
  };
  timer = setInterval(go, 5000);
  go();
  return go;
}
let lastOffline = 0;
function offline(e) {
  if (Date.now() - lastOffline > 30000) { lastOffline = Date.now(); fail(e); }
}

function showFrame() {
  $app.replaceChildren(h("div", { class: "frame" },
    h("nav", { class: "side", "aria-label": "Pages" }, h("div", { class: "brand" }, h("img", { src: "icon.svg", alt: "" }), "VPN panel"),
      Object.entries(pages).map(([id, [name, d]]) => h("a", { href: "#" + id, "data-page": id }, icon(d), h("span", {}, name))),
      h("div", { class: "foot" }, h("button", { onclick: act(async () => { await api("POST", "logout"); showLogin(); }) }, "Sign out"))),
    h("main", { id: "main" })));
  route();
}
function route() {
  const main = document.getElementById("main");
  if (!main) return;
  stopPage();
  const id = pages[location.hash.slice(1)] ? location.hash.slice(1) : "overview";
  document.querySelectorAll("[data-page]").forEach((a) => a.dataset.page === id ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current"));
  document.title = pages[id][0] + " - VPN panel";
  main.replaceChildren();
  pages[id][2](main);
  scrollTo(0, 0);
}
addEventListener("hashchange", route);

// ---- overview ----
let hours = 24;
function pageOverview(main) {
  const tiles = h("div", { class: "tiles" }), machine = h("div", { class: "tiles" }), services = h("div"), charts = h("div", { class: "grid2" }), warn = h("div", { hidden: true });
  const ranges = [[1, "1 hour"], [24, "24 hours"], [168, "7 days"], [720, "30 days"]];
  const seg = h("div", { class: "seg", role: "group", "aria-label": "Time range" }, ranges.map(([n, t]) => h("button", { "aria-pressed": String(n === hours), onclick: (e) => {
    hours = n;
    seg.querySelectorAll("button").forEach((b) => b.setAttribute("aria-pressed", String(b === e.currentTarget)));
    drawCharts();
  } }, t)));
  main.append(h("div", { class: "head" }, h("h1", {}, "Overview")), h("div", { class: "stack" }, warn, tiles, machine, h("div", { class: "row" }, seg), charts, h("section", { class: "card" }, h("h2", {}, "Services"), services)));
  const mine = turn;
  let hasProxy = false;
  async function drawCharts() {
    try {
      const want = hours, p = await api("GET", "history?hours=" + want);
      if (mine !== turn || want !== hours) return;
      const card = (title, body) => h("section", { class: "card" }, h("div", { class: "card-head" }, h("h2", {}, title)), body);
      charts.replaceChildren(
        card("VPN traffic", lines(p, [{ key: "down", name: "Download" }, { key: "up", name: "Upload" }], bits)),
        card("Processor and memory", lines(p, [{ key: "cpu", name: "Processor" }, { key: "mem", name: "Memory" }], pct, 100)),
        card("All server traffic", lines(p, [{ key: "net", name: "In and out" }], bits)),
        hasProxy ? card("Telegram proxy connections", lines(p, [{ key: "px", name: "Connections" }], (v) => v < 10 ? String(+v.toFixed(1)) : count(v))) : "");
    } catch (e) { fail(e); }
  }
  let lastCharts = 0;
  every(() => api("GET", "overview"), (d) => {
    const y = d.system, share = (a, b) => (b ? (100 * a) / b : 0);
    const down = d.services.filter((x) => x.state !== "active");
    warn.className = "note bad";
    warn.hidden = !down.length;
    warn.textContent = down.length ? down.map((x) => x.name).join(" and ") + (down.length > 1 ? " are" : " is") + " not running. Open the Server page to start it or read its log." : "";
    tiles.replaceChildren(
      tile("Online now", d.online + " of " + d.users, d.paused ? d.paused + " paused" : "VPN users"),
      tile("Download now", bits(d.down_bps), "Upload " + bits(d.up_bps)),
      tile("Used today", bytes(d.today[0] + d.today[1]), "This month " + bytes(d.month[0] + d.month[1])),
      d.proxy ? tile("Telegram connections", count(d.proxy_connections), "right now") : tile("Uptime", span(y.uptime), y.hostname));
    machine.replaceChildren(
      tile("Processor", pct(y.cpu), "Load " + y.load, y.cpu),
      tile("Memory", mem(y.mem_used), "of " + mem(y.mem_total), share(y.mem_used, y.mem_total)),
      tile("Disk", mem(y.disk_used), "of " + mem(y.disk_total), share(y.disk_used, y.disk_total)),
      tile("Server traffic", bits(y.net_down + y.net_up), "Up for " + span(y.uptime)));
    services.replaceChildren(h("ul", { class: "plain" }, d.services.map((x) => h("li", {}, x.name, serviceState(x)))));
    if (Date.now() - lastCharts > 60000) { hasProxy = d.proxy; lastCharts = Date.now(); drawCharts(); }
  });
}
function serviceState(x) {
  if (x.state === "active") return dot("good", "Running");
  if (x.state === "activating") return dot("warn", "Starting");
  return dot("bad", x.state === "failed" ? "Failed" : "Stopped");
}

// ---- VPN users ----
const statusText = { active: "", disabled: "Paused", expired: "Expired", over_limit: "Data limit reached", deleted: "Deleted" };
function userState(u) {
  if (u.status !== "active") return dot(u.status === "disabled" ? "" : "warn", statusText[u.status]);
  if (u.online) return dot("good", "Online");
  return dot("", u.handshake ? "Seen " + ago(u.handshake) : "Never connected");
}
let sortBy = "name";
function pageUsers(main) {
  const body = h("tbody"), search = h("input", { type: "search", placeholder: "Search", "aria-label": "Search users", oninput: () => draw() });
  const sort = h("select", { "aria-label": "Sort by", value: sortBy, onchange: () => { sortBy = sort.value; draw(); } }, h("option", { value: "name" }, "Sort by name"), h("option", { value: "used" }, "Sort by data used"), h("option", { value: "seen" }, "Sort by last seen"));
  sort.value = sortBy;
  const empty = h("div", { class: "empty", hidden: true });
  let list = [], archived = [], showDeleted = false;
  const add = h("button", { class: "primary", onclick: () => editUser(null, reload) }, "Add user");
  const deleted = h("button", { "aria-pressed": "false", onclick: () => { showDeleted = !showDeleted; draw(); } }, "Show deleted users");
  main.append(h("div", { class: "head" }, h("h1", {}, "VPN users"), h("div", { class: "row" }, deleted, add)),
    h("section", { class: "card" }, h("div", { class: "card-head" }, search, h("div", {}, sort)),
      h("div", { class: "scroll" }, h("table", { class: "cards" }, h("thead", {}, h("tr", {}, ["Name", "Status", "Speed now", "Data used", ""].map((t) => h("th", {}, t)))), body), empty)));
  function draw() {
    const q = search.value.trim().toLowerCase();
    const current = showDeleted ? archived : list;
    deleted.textContent = showDeleted ? "Show VPN users" : `Show deleted users (${archived.length})`;
    deleted.setAttribute("aria-pressed", String(showDeleted));
    add.hidden = showDeleted;
    const shown = current.filter((u) => (u.name + " " + u.note + " " + u.ip).toLowerCase().includes(q));
    shown.sort((a, b) => sortBy === "used" ? b.month_down + b.month_up - a.month_down - a.month_up : sortBy === "seen" ? b.handshake - a.handshake : a.name.localeCompare(b.name));
    const focused = document.activeElement?.dataset?.key;
    body.replaceChildren(...shown.map((u) => {
      const usage = u.quota_bytes
        ? [bytes(u.used_bytes) + " of " + bytes(u.quota_bytes), h("span", { class: "muted small" }, u.quota_period === "month" ? (showDeleted ? " in deletion month" : " this month") : " in total"), meter((100 * u.used_bytes) / u.quota_bytes)]
        : [bytes(u.month_down + u.month_up), h("span", { class: "muted small" }, showDeleted ? " in deletion month" : " this month")];
      return h("tr", {},
        h("td", {}, h("button", { class: "linkish", "data-key": u.id + "n", onclick: () => userDetails(u.id, () => current, reload) }, u.name), h("div", { class: "muted small break" }, [u.note, u.expires_at && u.status !== "expired" ? "until " + date(u.expires_at) : ""].filter(Boolean).join(", ") || u.ip)),
        h("td", {}, userState(u), !!u.deleted_at && h("div", { class: "muted small" }, date(u.deleted_at))),
        h("td", { class: "num wide", "data-label": "Now" }, u.online ? "↓ " + bits(u.down_bps) + "  ↑ " + bits(u.up_bps) : h("span", { class: "muted" }, "-")),
        h("td", { class: "num wide" }, usage),
        h("td", { class: "wide" }, h("div", { class: "row end" }, showDeleted ? h("button", { onclick: () => userDetails(u.id, () => archived, reload) }, "View data") : [
          h("button", { "data-key": u.id + "c", onclick: () => connectUser(u, reload) }, "Connect"),
          h("button", { "data-key": u.id + "e", onclick: act(async () => { await api("POST", `users/${u.id}/enabled`, { enabled: !u.enabled }); toast(u.enabled ? u.name + " is paused" : u.name + " is enabled"); await reload(); }) }, u.enabled ? "Pause" : "Enable"),
          h("button", { class: "danger", onclick: () => deleteUser(u, reload) }, "Delete")])));
    }));
    if (focused) document.querySelector(`[data-key="${CSS.escape(focused)}"]`)?.focus();
    empty.hidden = shown.length > 0;
    empty.textContent = current.length ? "No user matches your search." : showDeleted ? "No deleted users." : "No users yet. Add one for every phone or computer.";
  }
  const reload = every(() => Promise.all([api("GET", "users"), api("GET", "users?deleted=true")]), ([active, removed]) => { list = active; archived = removed; draw(); });
}

const GB = 1e9;
function editUser(u, after) {
  const v = (x) => (x ? String(x) : "");
  const name = h("input", { required: true, maxlength: 40, value: u?.name || "", autocomplete: "off" });
  const note = h("input", { maxlength: 200, value: u?.note || "", autocomplete: "off" });
  const num = (value) => h("input", { type: "number", min: 0, step: "any", inputmode: "decimal", placeholder: "No limit", value });
  const quota = num(v(u && u.quota_bytes / GB)), down = num(v(u && u.down_kbps / 1000)), up = num(v(u && u.up_kbps / 1000));
  const period = h("select", {}, h("option", { value: "month" }, "per month"), h("option", { value: "total" }, "in total"));
  period.value = u?.quota_period || "month";
  const pad = (n) => String(n).padStart(2, "0"), e = u?.expires_at ? new Date((u.expires_at - 1) * 1000) : null;
  const until = h("input", { type: "date", value: e ? `${e.getFullYear()}-${pad(e.getMonth() + 1)}-${pad(e.getDate())}` : "" });
  const err = h("p", { class: "err", role: "alert" });
  const btn = h("button", { class: "primary" }, u ? "Save" : "Add user");
  const d = dialog(u ? "Edit " + u.name : "Add a user", h("form", { class: "form", onsubmit: async (ev) => {
    ev.preventDefault();
    btn.disabled = true; err.textContent = "";
    // The chosen day still counts: access ends at the midnight after it.
    const [Y, M, D] = until.value.split("-").map(Number);
    const body = { name: name.value.trim(), note: note.value.trim(), quota_bytes: Math.round((+quota.value || 0) * GB), quota_period: period.value,
      down_kbps: Math.round((+down.value || 0) * 1000), up_kbps: Math.round((+up.value || 0) * 1000), expires_at: until.value ? Math.floor(new Date(Y, M - 1, D + 1).getTime() / 1000) : 0 };
    try {
      const r = await api(u ? "PUT" : "POST", u ? "users/" + u.id : "users", body);
      d.close(); toast(u ? "Saved" : "User added");
      await after();
      if (!u) connectUser({ id: r.id, name: body.name, has_config: true }, after);
    } catch (x) { err.textContent = x.message; }
    btn.disabled = false;
  } },
    field("Name", name, !u && "Use one user per device. Two devices with the same user disconnect each other."), field("Note", note),
    h("div", { class: "two" }, field("Data limit in GB", quota, "Download and upload together."), field("Counted", period)),
    h("div", { class: "two" }, field("Download limit in Mbit/s", down), field("Upload limit in Mbit/s", up)),
    field("Last day of access", until, "Leave empty for no end."), err,
    h("div", { class: "row end" }, h("button", { type: "button", onclick: () => d.close() }, "Cancel"), btn)));
  name.focus();
}

function connectUser(u, after) {
  if (!u.has_config) {
    const d = dialog("Connect " + u.name, h("p", {}, "This user was set up before the panel was installed, so the panel does not have the private key and cannot show a QR code. The device that uses it keeps working."),
      h("p", {}, "You can make new keys. The device then has to be connected again with the new QR code."),
      closeRow(h("button", { class: "danger", onclick: act(async () => { await api("POST", `users/${u.id}/keys`); d.close(); await after(); connectUser({ ...u, has_config: true }, after); }) }, "Make new keys")));
    return;
  }
  dialog("Connect " + u.name,
    h("p", {}, "Install the AmneziaWG app from the App Store or Google Play. In the app, tap +, choose to scan a QR code, and scan this:"),
    h("div", { class: "qr" }, h("img", { src: `/api/users/${u.id}/qr`, alt: "QR code with the VPN settings of " + u.name })),
    h("p", { class: "hint" }, "On a computer, download the file and import it in the AmneziaWG program. The ordinary WireGuard app does not work. The code contains a private key, so only show it to this user."),
    closeRow(h("a", { class: "btn primary", href: `/api/users/${u.id}/config`, download: "" }, "Download file")));
}

function deleteUser(u, after) {
  confirmBox("Delete " + u.name + "?", "VPN access will be revoked. The user record and saved traffic history will remain in Deleted users.", "Delete", async () => {
    await api("DELETE", "users/" + u.id);
    toast(u.name + " was deleted");
    await after();
  });
}

function userDetails(id, list, after) {
  const u = list().find((x) => x.id === id);
  if (!u) return;
  const limit = (k) => (k ? k / 1000 + " Mbit/s" : "no limit");
  const reopen = async () => { d.close(); await after(); };
  const d = dialog(u.name, h("div", {}, userState(u)),
    h("dl", { class: "facts" }, ...[["VPN address", u.ip], ["Connected from", u.endpoint || "-"], [u.deleted_at ? "Month of deletion" : "This month", `${bytes(u.month_down)} down, ${bytes(u.month_up)} up`], ["Since last reset", `${bytes(u.total_down)} down, ${bytes(u.total_up)} up`],
      ["Data limit", u.quota_bytes ? bytes(u.quota_bytes) + (u.quota_period === "month" ? " per month" : " in total") : "no limit"], ["Speed limit", `${limit(u.down_kbps)} down, ${limit(u.up_kbps)} up`],
      ["Access until", u.expires_at ? date(u.expires_at - 1) : "no end"], ["Added", date(u.created_at)], u.deleted_at && ["Deleted", new Date(u.deleted_at * 1000).toLocaleString()], u.handshake && ["Last connected", new Date(u.handshake * 1000).toLocaleString()], u.note && ["Note", u.note]].filter(Boolean).flatMap(([k, t]) => [h("dt", {}, k), h("dd", {}, t)])),
    h("h2", {}, u.deleted_at ? "Traffic during the last 30 days before deletion" : "Traffic per day"), dayBars(u.days, u.deleted_at),
    !u.deleted_at && h("div", { class: "row" },
      h("button", { onclick: () => { d.close(); editUser(u, after); } }, "Edit"),
      h("button", { onclick: () => { d.close(); connectUser(u, after); } }, "Connect"),
      h("button", { onclick: act(async () => { await api("POST", `users/${id}/reset`); toast("Counter set to zero"); await reopen(); }) }, "Reset data counter"),
      h("button", { onclick: () => confirmBox("Make new keys?", u.name + " is disconnected until the device is set up again with the new QR code.", "Make new keys", async () => { await api("POST", `users/${id}/keys`); await reopen(); connectUser({ ...u, has_config: true }, after); }) }, "New keys"),
      h("button", { class: "danger", onclick: () => deleteUser(u, reopen) }, "Delete")),
    closeRow());
}

// ---- Telegram proxy ----
const missing = (main, what) => main.append(h("div", { class: "card empty" }, what + " is not installed. Run the install command again without the option that left it out."));
async function pageProxy(main) {
  main.append(h("div", { class: "head" }, h("h1", {}, "Telegram proxy")));
  const mine = turn;
  let p;
  try { p = await api("GET", "proxy"); } catch (e) { if (mine === turn && !(e instanceof SignedOut)) missing(main, "The Telegram proxy"); return; }
  if (mine !== turn) return;
  const tiles = h("div", { class: "tiles" }), days = h("div");
  const manual = [["Proxy type", "MTProto"], ["Server", p.server], ["Port", String(p.port)], ["Secret", p.secret]];
  main.append(h("div", { class: "stack" }, tiles,
    h("div", { class: "grid2" },
      h("section", { class: "card stack" }, h("h2", {}, "Share the proxy"), h("p", { class: "muted" }, "Choose your device to open Telegram, or scan the code. Both links use the same proxy."),
        h("div", { class: "row" },
          h("a", { class: "btn primary", href: p.link, target: "_blank", rel: "noreferrer" }, "Open on iPhone"),
          h("a", { class: "btn primary", href: p.android_link }, "Open on Android")),
        h("div", { class: "row" },
          h("button", { onclick: act(() => copy(p.link)) }, "Copy iPhone link"),
          h("button", { onclick: act(() => copy(p.android_link)) }, "Copy Android link")),
        h("div", { class: "qr" }, h("img", { src: "/api/proxy/qr", alt: "QR code with the proxy link" }))),
      h("section", { class: "card stack" }, h("h2", {}, "Manual proxy configuration"),
        h("p", { class: "muted" }, "If neither link opens, go to Telegram Settings > Data and Storage > Proxy Settings, add an MTProto proxy and enter these values."),
        manual.map(([label, value]) => h("div", { class: "proxy-field" },
          field(label, h("input", { value, readonly: true, spellcheck: "false" })),
          h("button", { "aria-label": "Copy " + label.toLowerCase(), onclick: act(() => copy(value)) }, "Copy"))),
        h("div", { class: "row" }, h("button", { onclick: act(() => copy(manual.map(([label, value]) => label + ": " + value).join("\n"))) }, "Copy all proxy details")),
        h("p", { class: "muted small" }, "To anyone watching, the connection looks like a visit to " + p.domain + "."),
        h("div", {}, h("button", { onclick: newLink }, "Make a new link")))),
    h("section", { class: "card" }, h("div", { class: "card-head" }, h("h2", {}, "Traffic per day")), days)));
  days.append(dayBars(p.days));
  function newLink() {
    const dom = h("input", { value: p.domain, required: true, autocapitalize: "none" }), err = h("p", { class: "err", role: "alert" }), btn = h("button", { class: "primary" }, "Make new link");
    const d = dialog("Make a new proxy link", h("p", {}, "The old link stops working for everybody. Use this when the link got into the wrong hands."), h("form", { class: "form", onsubmit: async (e) => {
      e.preventDefault(); btn.disabled = true;
      try { await api("POST", "proxy/secret", { domain: dom.value }); d.close(); toast("New link is ready"); route(); } catch (x) { err.textContent = x.message; btn.disabled = false; }
    } }, field("Site to look like", dom, "A well-known site that is not blocked where you are."), err, h("div", { class: "row end" }, h("button", { type: "button", onclick: () => d.close() }, "Cancel"), btn)));
  }
  every(() => api("GET", "proxy"), (x) => tiles.replaceChildren(
    tile("Status", x.running ? "Running" : "Not running", x.running ? "" : "See the Server page"), tile("Connections", count(x.connections), "right now"),
    tile("Speed now", bits(x.down_bps + x.up_bps)), tile("This month", bytes(x.month_down + x.month_up), "In total " + bytes(x.total_down + x.total_up))));
}

// ---- WhatsApp proxy ----
async function pageWhatsApp(main) {
  main.append(h("div", { class: "head" }, h("h1", {}, "WhatsApp proxy")));
  const mine = turn, content = h("div", { class: "stack" });
  main.append(content);
  let p;
  try { p = await api("GET", "whatsapp"); } catch (e) { if (mine === turn) fail(e); return; }
  if (mine !== turn) return;
  if (!p.installed) {
    content.append(h("section", { class: "card stack" }, h("h2", {}, "WhatsApp proxy is not installed"),
      h("p", {}, "Build this version of VPN panel and run the installer with --with-whatsapp. See the README for setup and ports.")));
    return;
  }
  const status = h("div", { class: "tiles" });
  const details = [["Proxy host", p.host], ["Chat port", String(p.chat_port)], ["Media port", String(p.media_port)]];
  const controls = h("div", { class: "row" });
  const update = (x) => {
    status.replaceChildren(tile("Service", x.state === "active" ? "Running" : x.state === "activating" ? "Starting" : x.state === "failed" ? "Failed" : x.state === "inactive" ? "Stopped" : "Unknown"),
      tile("Proxy sessions", x.connections == null ? "Unavailable" : count(x.connections), "Current HAProxy sessions"));
    const running = x.state === "active" || x.state === "activating";
    const action = (name) => act(async () => {
      await api("POST", "services/whatsapp/" + name);
      if (mine === turn) route();
    });
    controls.replaceChildren(
      h("button", { onclick: action(running ? "restart" : "start") }, running ? "Restart" : "Start"),
      ...(running ? [h("button", { class: "danger", onclick: () => confirmBox("Stop WhatsApp proxy?", "This disconnects WhatsApp users of this proxy.", "Stop", async () => {
        await api("POST", "services/whatsapp/stop");
        if (mine === turn) route();
      }) }, "Stop")] : []),
      h("a", { class: "btn", href: "#server" }, "Service logs"));
  };
  update(p);
  content.append(status, h("div", { class: "grid2" },
    h("section", { class: "card stack" }, h("h2", {}, "Manual proxy configuration"),
      details.map(([label, value]) => h("div", { class: "proxy-field" },
        field(label, h("input", { value, readonly: true, spellcheck: "false" })),
        h("button", { "aria-label": "Copy " + label.toLowerCase(), onclick: act(() => copy(value)) }, "Copy"))),
      h("div", { class: "row" }, h("button", { onclick: act(() => copy(details.map(([label, value]) => label + ": " + value).join("\n"))) }, "Copy all proxy details"))),
    h("section", { class: "card stack" }, h("h2", {}, "Connect on iPhone or Android"),
      h("ol", {}, ["Open WhatsApp and go to Settings.", "Open Storage and data, then Proxy.", "Choose Set up proxy and enter the host, chat port and media port shown here.", "Save and check the connection."].map(t => h("li", {}, t))),
      h("p", { class: "muted small" }, "Supports messages and media. Voice and video calls are not supported by WhatsApp proxies."),
      h("h2", {}, "Service controls"), controls)));
  every(() => api("GET", "whatsapp"), update);
}

// ---- LAN-only L2TP ----
async function pageL2TP(main) {
  main.append(h("div", { class: "head" }, h("h1", {}, "Home LAN (L2TP)")));
  const mine = turn, content = h("div", { class: "stack" });
  main.append(content);
  let p;
  try { p = await api("GET", "l2tp"); } catch (e) { if (mine === turn) fail(e); return; }
  if (mine !== turn) return;
  if (!p.installed) {
    content.append(h("section", { class: "card stack" }, h("h2", {}, p.invalid ? "Invalid L2TP profile" : "L2TP is not configured"),
      h("p", {}, "An administrator must provision the restricted L2TP service on this server before it can be controlled here. See the README.")));
    return;
  }
  const status = h("div", { class: "tiles" }), controls = h("div", { class: "row" });
  const details = [["Connection type", "L2TP VPN client"], ["LNS address", p.host], ["Hostname", p.hostname], ["Handshake interval (s)", "60"], ["PPP user name", p.username], ["Authentication", "CHAP"]];
  const sourceInput = h("input", { value: p.allowed_source === "any" ? "" : p.allowed_source, type: "text", inputmode: "decimal", spellcheck: "false", maxlength: 15 });
  const currentSource = h("dd", {}, p.allowed_source);
  const save = async (source) => {
    await api("PUT", "l2tp/allowed-source", { allowed_source: source });
    toast("Source setting saved. Start L2TP to apply it.");
    if (mine === turn) route();
  };
  const saveSource = h("button", { onclick: act(() => save(sourceInput.value.trim())) }, "Save IP");
  const allowAny = h("button", { onclick: () => confirmBox("Allow dynamic public IPs?", "Any IPv4 source can attempt to reach UDP 1701. Tunnel and PPP authentication and LAN-only traffic restrictions remain enabled. Plain L2TP is not encrypted.", "Allow any IP", () => save("any")) }, "Allow any IP");
  const row = ([label, value]) => h("div", { class: "proxy-field" },
    field(label, h("input", { value, readonly: true, spellcheck: "false" })),
    h("button", { onclick: act(() => copy(value)), "aria-label": "Copy " + label }, "Copy"));
  const secrets = h("div", { class: "stack" });
  const reveal = () => secrets.replaceChildren(h("button", { onclick: act(async () => {
    const s = await api("GET", "l2tp/credentials");
    if (mine !== turn) return;
    secrets.replaceChildren(row(["Tunnel password", s.tunnel_password]), row(["PPP password", s.password]), h("button", { onclick: reveal }, "Hide passwords"));
  }) }, "Show passwords"));
  reveal();
  const update = (x) => {
    status.replaceChildren(tile("Service", x.state || "Unknown"), tile("Router tunnel", x.connected ? "Connected" : "Not connected", "PPP link status; LAN reachability not verified"));
    currentSource.textContent = x.allowed_source === "any" ? "Any IPv4 (dynamic IP)" : x.allowed_source || "Unavailable";
    saveSource.disabled = !["inactive", "failed"].includes(x.state);
    allowAny.disabled = saveSource.disabled || x.allowed_source === "any";
    const running = x.state === "active" || x.state === "activating";
    const action = (name) => () => confirmBox(name[0].toUpperCase() + name.slice(1) + " L2TP?", name === "stop" ? "This disconnects the home router." : "Use only with a restricted test profile. The router may change its default route; verify home internet before leaving it connected.", name, async () => {
      await api("POST", "services/l2tp/" + name);
      if (mine === turn) route();
    });
    controls.replaceChildren(h("button", { onclick: action(running ? "restart" : "start") }, running ? "Restart" : "Start"),
      running && h("button", { class: "danger", onclick: action("stop") }, "Stop"), h("a", { class: "btn", href: "#server" }, "Service logs"));
  };
  update(p);
  content.append(status, h("div", { class: "grid2" },
    h("section", { class: "card stack" }, h("h2", {}, "Router settings"), details.map(row), secrets),
    h("section", { class: "card stack" }, h("h2", {}, "Network"),
      h("dl", { class: "facts" }, [["Home LAN", p.home_lan], ["VPS tunnel IP", p.local_ip], ["Router tunnel IP", p.peer_ip]].flatMap(([k, v]) => [h("dt", {}, k), h("dd", {}, v)]), h("dt", {}, "Allowed public source"), currentSource),
      h("div", { class: "stack" }, field("Allowed source IP (optional)", sourceInput, "Stop L2TP before changing this setting. Allow any IP for a changing home address, or enter a fixed public IPv4 to restrict access."), h("div", { class: "row" }, saveSource, allowAny)),
      h("p", {}, "Plain L2TP is not encrypted. Do not transmit sensitive data. Home internet must remain on the normal router WAN; verify its public IP and LAN access after connecting."),
      h("h2", {}, "Service controls"), controls)));
  every(() => api("GET", "l2tp"), update);
}

// ---- ad blocking ----
const popular = ["tiktok", "youtube", "facebook", "instagram", "snapchat", "twitter", "netflix", "discord", "roblox", "twitch", "whatsapp", "telegram"];
async function pageAdblock(main) {
  main.append(h("div", { class: "head" }, h("h1", {}, "Ad blocking"), h("a", { class: "btn", href: "/adguard/", target: "_blank" }, "Open AdGuard Home")));
  const mine = turn, wrapEl = h("div", { class: "stack" });
  main.append(wrapEl);
  let showAll = false;
  const load = async () => {
    let d;
    try { d = await api("GET", "adguard"); } catch (e) {
      if (mine !== turn || e instanceof SignedOut) return;
      wrapEl.replaceChildren(h("div", { class: "card empty" }, e.message));
      return;
    }
    if (mine !== turn) return;
    const t = d.stats, share = t.num_dns_queries ? (100 * t.num_blocked_filtering) / t.num_dns_queries : 0, on = d.status.protection_enabled;
    const top = (list, name) => list?.length ? h("ul", { class: "plain" }, list.slice(0, 8).map((o) => { const [k, n] = Object.entries(o)[0]; return h("li", {}, h("span", { class: "break" }, name ? name(k) : k), h("span", { class: "num muted" }, count(n))); })) : h("div", { class: "empty" }, "Nothing yet.");
    const blocked = new Set(d.blocked_services);
    const services = d.services.filter((x) => showAll || popular.includes(x.id) || blocked.has(x.id)).sort((a, b) => a.name.localeCompare(b.name));
    const site = h("input", { placeholder: "example.com", "aria-label": "Site name", autocapitalize: "none", required: true });
    const rule = (action) => act(async () => { if (!site.reportValidity()) return; await api("POST", "adguard/rule", { domain: site.value, action }); toast(action === "block" ? "Site blocked" : "Site allowed"); await load(); });
    const nice = (r) => { const m = r.match(/^(@@)?\|\|(.+)\^$/); return m ? [m[2], m[1] ? "Always allowed" : "Blocked"] : [r, "Custom rule"]; };
    wrapEl.replaceChildren(
      h("section", { class: "card" }, toggle("Block ads and trackers for everyone on the VPN", on ? "Blocking is on." : "Blocking is off. Names are still looked up.", on, async (e) => {
        const want = e.currentTarget.checked;
        try { await api("POST", "adguard/protection", { enabled: want }); toast(want ? "Blocking is on" : "Blocking is off"); } catch (x) { fail(x); }
        load();
      })),
      h("div", { class: "tiles" }, tile("Lookups", count(t.num_dns_queries), "last 7 days"), tile("Blocked", count(t.num_blocked_filtering), pct(share) + " of all lookups"),
        tile("Average answer time", Math.round(t.avg_processing_time * 1000) + " ms"), tile("Block rules", count((d.filters || []).filter((f) => f.enabled).reduce((n, f) => n + f.rules_count, 0)), ((n) => n + (n === 1 ? " list" : " lists"))((d.filters || []).filter((f) => f.enabled).length))),
      h("section", { class: "card stack" }, h("h2", {}, "Block apps"), !on && h("p", { class: "err", role: "status" }, "Protection is off. Selected apps are not currently blocked."), d.dns_ok === false && h("p", { class: "err", role: "status" }, "AdGuard DNS is unavailable. VPN users temporarily use public DNS without filtering."), d.force_dns === false && h("p", { class: "muted" }, "Forced VPN DNS is off; some devices may bypass blocking."), h("p", { class: "muted" }, "Tap an app to block or unblock it for VPN users. Blocking an app enables protection, enforces VPN DNS and removes any global app-unblocking schedule. Reconnect the VPN and restart the app if it has cached connections. Disable strict Private DNS on Android; DNS-over-HTTPS or direct IP connections can still bypass DNS blocking."),
        h("div", { class: "chips" }, services.map((x) => h("button", { "aria-pressed": String(blocked.has(x.id)), onclick: act(async () => { const want = !blocked.has(x.id); try { await api("POST", "adguard/services", { id: x.id, blocked: want }); toast(x.name + (want ? " blocked" : " unblocked")); } finally { await load(); } }) }, x.name, blocked.has(x.id) ? " (blocked)" : ""))),
        h("div", {}, h("button", { onclick: () => { showAll = !showAll; load(); } }, showAll ? "Show fewer" : `Show all ${d.services.length} apps`))),
      h("section", { class: "card stack" }, h("h2", {}, "Block or allow a site"),
        h("form", { class: "row", onsubmit: (e) => e.preventDefault() }, h("div", {}, site), h("button", { type: "button", onclick: rule("block") }, "Block"), h("button", { type: "button", onclick: rule("allow") }, "Always allow")),
        d.rules.length > 0 && h("ul", { class: "plain" }, d.rules.map((r) => { const [n, k] = nice(r); return h("li", {}, h("span", { class: "break" }, n, h("span", { class: "muted small" }, "  " + k)), h("button", { onclick: act(async () => { await api("POST", "adguard/rule", { action: "remove", rule: r }); await load(); }) }, "Remove")); }))),
      h("div", { class: "grid2" }, h("section", { class: "card" }, h("h2", {}, "Most blocked"), top(t.top_blocked_domains)), h("section", { class: "card" }, h("h2", {}, "Lookups per user"), top(t.top_clients, (ip) => d.names[ip] || ip))));
  };
  load();
}

// ---- server ----
function pageServer(main) {
  const facts = h("dl", { class: "facts" }), list = h("tbody"), events = h("div");
  main.append(h("div", { class: "head" }, h("h1", {}, "Server")), h("div", { class: "stack" },
    h("section", { class: "card" }, h("h2", {}, "Services"), h("div", { class: "scroll" }, h("table", { class: "cards" }, h("thead", {}, h("tr", {}, ["Service", "Status", "Memory", ""].map((t) => h("th", {}, t)))), list))),
    h("section", { class: "card stack" }, h("h2", {}, "This server"), facts),
    h("section", { class: "card" }, h("h2", {}, "Activity"), events)));
  const doIt = (x, action, text) => act(async () => { await api("POST", `services/${x.id}/${action}`); toast(x.name + " " + text); setTimeout(go, 1500); });
  const logs = (x) => act(async () => { const r = await api("GET", `services/${x.id}/logs`); const pre = h("pre", { tabindex: 0 }, r.text || "The log is empty."); const d = dialog(x.name + " log", pre, closeRow()); d.classList.add("wide"); pre.scrollTop = pre.scrollHeight; });
  const go = every(() => Promise.all([api("GET", "overview"), api("GET", "events")]), ([d, ev]) => {
    const y = d.system;
    list.replaceChildren(...d.services.map((x) => {
      const running = x.state === "active";
      return h("tr", {}, h("td", {}, h("span", { class: "name" }, x.name), running && x.since && h("div", { class: "muted small" }, "for " + span(Date.now() / 1000 - x.since))), h("td", {}, serviceState(x)),
        h("td", { class: "num wide", "data-label": "Memory" }, x.memory ? mem(x.memory) : "-"),
        h("td", { class: "wide" }, h("div", { class: "row end" }, h("button", { onclick: logs(x) }, "Log"),
          running || x.id === "panel" ? h("button", { onclick: doIt(x, "restart", "was restarted") }, "Restart") : h("button", { onclick: doIt(x, "start", "was started") }, "Start"),
          running && x.id !== "panel" && h("button", { onclick: () => confirmBox("Stop " + x.name + "?", x.id === "vpn" ? "Everyone is disconnected from the VPN. If you opened this panel through the VPN, you lose it too." : x.id === "adguard" ? "Ads are no longer blocked. VPN users keep internet access through a public DNS server." : x.id === "whatsapp" ? "WhatsApp users of this proxy will be disconnected." : x.id === "l2tp" ? "This disconnects the home router." : "Telegram stops working for everyone who uses the proxy.", "Stop", async () => { await api("POST", `services/${x.id}/stop`); go(); }) }, "Stop"))));
    }));
    facts.replaceChildren(...[["Name", y.hostname], ["System", y.os], ["Kernel", y.kernel], ["Processors", String(y.cpus)], ["Running for", span(y.uptime)], ["Swap", y.swap_total ? mem(y.swap_used) + " of " + mem(y.swap_total) : "none"], ["Panel version", d.version]].flatMap(([k, t]) => [h("dt", {}, k), h("dd", {}, t)]));
    events.replaceChildren(ev.length ? h("ul", { class: "plain" }, ev.slice(0, 50).map((x) => h("li", {}, h("span", { class: "break" }, x.text), h("span", { class: "muted small num" }, (x.ip ? x.ip + ", " : "") + dateTime(x.time))))) : h("div", { class: "empty" }, "Nothing yet."));
  });
}

// ---- settings ----
async function pageSettings(main) {
  main.append(h("div", { class: "head" }, h("h1", {}, "Settings")));
  const mine = turn;
  let d;
  try { d = await api("GET", "settings"); } catch (e) { fail(e); return; }
  if (mine !== turn) return;
  const v = d.settings;
  const host = h("input", { value: v.public_host, required: true, autocapitalize: "none" });
  const port = (n, min) => h("input", { type: "number", min, max: 65535, value: n, required: true });
  const vpn = port(v.vpn_public_port, 1), px = port(v.proxy_public_port || 443, 1), pn = port(v.panel_public_port, 0);
  const force = toggle("Send all DNS lookups to AdGuard Home", "Redirects ordinary DNS and rejects DNS-over-TLS/QUIC while AdGuard is available. Strict Private DNS must be disabled; DNS-over-HTTPS may bypass filtering.", v.force_dns), iso = toggle("Keep VPN users apart", "Devices on the VPN cannot reach each other.", v.isolate);
  const err = h("p", { class: "err", role: "alert" });
  const save = h("button", { class: "primary" }, "Save");
  const cur = h("input", { type: "password", autocomplete: "current-password", required: true }), nw = h("input", { type: "password", autocomplete: "new-password", minlength: 10, maxlength: 72, required: true });
  const err2 = h("p", { class: "err", role: "alert" });
  main.append(h("div", { class: "stack" },
    h("form", { class: "card form", onsubmit: async (e) => {
      e.preventDefault(); save.disabled = true; err.textContent = "";
      try {
        await api("PUT", "settings", { public_host: host.value.trim(), vpn_public_port: +vpn.value, proxy_public_port: +px.value, panel_public_port: +pn.value, force_dns: force.querySelector("input").checked, isolate: iso.querySelector("input").checked });
        toast("Saved");
      } catch (x) { if (!(x instanceof SignedOut)) err.textContent = x.message; }
      save.disabled = false;
    } }, h("h2", {}, "Address and ports"),
      h("p", { class: "muted" }, "These go into QR codes and links. Change the ports only if your provider forwards a different public port to this server. Devices that are already connected need a new QR code after a change."),
      field("Server address", host, "The public IP address or a domain name."),
      h("div", { class: "two" }, field("Public VPN port (UDP)", vpn, "Goes to port " + d.vpn_port + " on this server."), d.proxy && field("Public Telegram proxy port (TCP)", px, "Goes to port " + d.proxy_port + " on this server.")),
      field("Public panel port (TCP)", pn, `Goes to port ${d.panel_port} on this server. 0 means it is not open to the internet. Through the VPN, the panel is always at https://${d.gateway}:${d.panel_port}`),
      h("h2", {}, "VPN"), d.adguard && force, iso, err, h("div", {}, save)),
    h("form", { class: "card form", onsubmit: async (e) => {
      e.preventDefault(); err2.textContent = "";
      try { await api("POST", "password", { current: cur.value, new: nw.value }); cur.value = nw.value = ""; toast("Password changed. Other devices were signed out."); } catch (x) { if (!(x instanceof SignedOut)) err2.textContent = x.message; }
    } }, h("h2", {}, "Password"), h("input", { type: "text", value: d.username, autocomplete: "username", hidden: true }), h("div", { class: "two" }, field("Current password", cur), field("New password", nw, "At least 10 characters.")), err2, h("div", {}, h("button", {}, "Change password"))),
    h("section", { class: "card stack" }, h("h2", {}, "Backup"), h("p", { class: "muted" }, "The file holds all users, settings and private keys, so keep it safe. To load it on a server, run “vpn-panel restore FILE” there."), h("div", {}, h("a", { class: "btn", href: "/api/backup", download: "" }, "Download backup"))),
    h("div", {}, h("button", { onclick: act(async () => { await api("POST", "logout"); showLogin(); }) }, "Sign out"))));
}

// ---- start ----
fetch("/api/events").then((r) => (r.ok ? showFrame() : showLogin()), showLogin);
