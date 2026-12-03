"use strict";

// openh web UI: a minimal chat that can show what happens inside a session.
// Every turn carries its timings and token usage and expands into the
// events behind it; the inspector shows the session's configuration, the
// per-input timings and the full event log, including the agent's raw
// output. Talks to the openh API on the same origin. All content is
// rendered with textContent; nothing is ever inserted as HTML.

const $ = (id) => document.getElementById(id);

const EVENT_TYPES = [
  "status", "text", "thinking", "tool_use", "tool_result", "usage",
  "result", "error", "permission_request", "permission_response",
];
const GROUPABLE = new Set(["text", "thinking"]);
const STORAGE_KEY = "openh.sessions.v2";   // [{id, agent, title}] in localStorage
const INSPECTOR_KEY = "openh.inspector";   // "1" when the inspector is open
const CURRENT_KEY = "openh.current";       // open session id, per tab

const state = {
  agents: {},              // name -> /v1/agents entry
  permissionChoice: "ask",
  id: null,                // open session id, or null for a new chat
  info: null,              // last GET /v1/sessions/{id}
  status: null,
  es: null,
  lastSeq: 0,
  events: [],              // every event of the open session, raw included
  turns: [],               // one per input, see startTurn
  agentMsg: null,          // agent message being streamed
  thinking: null,          // thinking block being streamed
  tool: null,              // last tool call, until its result arrives
  permissions: new Map(),  // permission id -> card
  list: { last: null },    // inspector event list (incrementally grouped)
  typesOff: new Set(),
};

// ---- helpers ----------------------------------------------------------------

function el(tag, className, text) {
  const e = document.createElement(tag);
  if (className) e.className = className;
  if (text !== undefined && text !== null) e.textContent = text;
  return e;
}

async function api(method, path, body) {
  const opts = { method, headers: {} };
  if (method === "POST") {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body || {});
  }
  const res = await fetch(path, opts);
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch (_) { /* not JSON */ }
  if (!res.ok) {
    const err = new Error((data && data.error && data.error.message) || `HTTP ${res.status}`);
    err.status = res.status;
    throw err;
  }
  return data;
}

function showError(err) {
  const node = $("error");
  node.textContent = err ? err.message || String(err) : "";
  node.hidden = !err;
}

function sessionPath(id) {
  return `/v1/sessions/${encodeURIComponent(id)}`;
}

function clip(s, n) {
  s = String(s || "").replace(/\s+/g, " ").trim();
  return s.length > n ? s.slice(0, n - 1) + "…" : s;
}

function dur(t) {
  if (t === null || t === undefined || !isFinite(t)) return "–";
  return t < 1000 ? `${Math.round(t)}ms` : `${(t / 1000).toFixed(t < 10000 ? 2 : 1)}s`;
}

function autoGrow() {
  const t = $("input");
  t.style.height = "auto";
  t.style.height = `${Math.min(t.scrollHeight, 200)}px`;
}

async function copy(text, button) {
  try {
    await navigator.clipboard.writeText(text);
    const label = button.textContent;
    button.textContent = "copied";
    setTimeout(() => { button.textContent = label; }, 1000);
  } catch (err) {
    showError(err);
  }
}

// highlightJSON returns pretty JSON as text nodes and spans (never HTML).
function highlightJSON(value) {
  const text = JSON.stringify(value, null, 2);
  const frag = document.createDocumentFragment();
  const re = /("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false|null)\b|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g;
  let last = 0;
  let m;
  while ((m = re.exec(text))) {
    if (m.index > last) frag.append(text.slice(last, m.index));
    const cls = m[1] ? (m[2] ? "j-key" : "j-str") : m[3] ? "j-lit" : "j-num";
    frag.append(el("span", cls, m[1] || m[0]));
    if (m[2]) frag.append(m[2]);
    last = re.lastIndex;
  }
  frag.append(text.slice(last));
  return frag;
}

function checkIcon() {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  for (const [k, v] of Object.entries({ viewBox: "0 0 24 24", width: "15", height: "15", fill: "none",
    stroke: "currentColor", "stroke-width": "2.2", "stroke-linecap": "round", "stroke-linejoin": "round",
    role: "img", "aria-label": "Allowed" })) svg.setAttribute(k, v);
  const path = document.createElementNS(ns, "path");
  path.setAttribute("d", "M5 12.5l4.5 4.5L19 7.5");
  svg.append(path);
  return svg;
}

// ---- server, agents, sessions list ----------------------------------------------

async function loadServer() {
  try {
    const h = await api("GET", "/healthz");
    $("server").textContent = h.version || "";
  } catch (_) {
    $("server").textContent = "offline";
  }
}

async function loadAgents() {
  const select = $("agent");
  const list = $("agents");
  try {
    const data = await api("GET", "/v1/agents");
    select.replaceChildren();
    list.replaceChildren();
    for (const a of data.agents || []) {
      state.agents[a.name] = a;
      const opt = el("option", "", a.available ? a.display_name : `${a.display_name} (not installed)`);
      opt.value = a.name;
      opt.disabled = !a.available;
      select.appendChild(opt);
      const caps = Object.entries(a.capabilities || {}).filter(([, v]) => v).map(([k]) => k);
      const row = el("div", a.available ? "on" : "off", a.display_name);
      row.title = `${a.name}\n${a.binary || "not installed"}\ncapabilities: ${caps.join(", ") || "none"}`;
      list.appendChild(row);
    }
    const first = [...select.options].find((o) => !o.disabled);
    if (first) select.value = first.value;
    syncPermissionMode();
    renderSessions();
  } catch (err) {
    list.replaceChildren(el("div", "off", `Agents unavailable: ${err.message}`));
  }
}

// syncPermissionMode keeps the permission picker valid for the selected
// agent: "Ask me" needs an agent that supports approvals.
function syncPermissionMode() {
  const picker = $("permission-mode");
  const a = state.agents[$("agent").value];
  const approvals = !a || !!(a.capabilities && a.capabilities.approvals);
  const ask = [...picker.options].find((o) => o.value === "ask");
  ask.disabled = !approvals;
  picker.value = state.permissionChoice === "ask" && !approvals ? "accept_edits" : state.permissionChoice;
  picker.parentElement.dataset.mode = picker.value;
}

function knownSessions() {
  try {
    const v = JSON.parse(localStorage.getItem(STORAGE_KEY) || "[]");
    return Array.isArray(v) ? v.filter((x) => x && typeof x.id === "string") : [];
  } catch (_) {
    return [];
  }
}

function saveSessions(list) {
  localStorage.setItem(STORAGE_KEY, JSON.stringify(list.slice(0, 50)));
  renderSessions();
}

// New sessions go to the top; existing ones keep their place in the list.
function rememberSession(entry) {
  const list = knownSessions();
  const i = list.findIndex((x) => x.id === entry.id);
  if (i >= 0) {
    list[i] = { ...list[i], ...entry };
    saveSessions(list);
  } else {
    saveSessions([entry, ...list]);
  }
}

function forgetSession(id) {
  saveSessions(knownSessions().filter((x) => x.id !== id));
}

function renderSessions() {
  const list = $("sessions");
  list.replaceChildren();
  const sessions = knownSessions();
  if (sessions.length === 0) {
    list.appendChild(el("li", "none", "No sessions yet"));
    return;
  }
  for (const s of sessions) {
    const b = el("button", s.id === state.id ? "active" : "");
    b.type = "button";
    b.title = s.id;
    b.append(el("span", "s-title", s.title || s.id), el("span", "s-agent", (state.agents[s.agent] || {}).display_name || s.agent || ""));
    b.addEventListener("click", () => openSession(s.id));
    const li = el("li");
    li.appendChild(b);
    list.appendChild(li);
  }
}

// ---- views ------------------------------------------------------------------

function resetView() {
  closeStream();
  state.lastSeq = 0;
  state.events = [];
  state.turns = [];
  state.agentMsg = null;
  state.thinking = null;
  state.tool = null;
  state.permissions.clear();
  state.list = { last: null };
  $("transcript").replaceChildren();
  $("event-list").replaceChildren();
  $("ev-count").textContent = "0";
  closeDetail();
  renderInputs();
  showError(null);
}

function newChat() {
  resetView();
  state.id = null;
  state.info = null;
  state.status = null;
  sessionStorage.removeItem(CURRENT_KEY);
  showLoading(false);
  $("main").classList.add("fresh");
  $("topbar").hidden = true;
  $("welcome").hidden = false;
  $("new-controls").hidden = false;
  renderInfo();
  setSendButton();
  renderSessions();
  $("input").disabled = false;
  $("input").focus();
}

async function openSession(id) {
  let info;
  try {
    info = await api("GET", sessionPath(id));
  } catch (err) {
    if (err.status === 404) forgetSession(id);
    showError(new Error(`${id}: ${err.message}`));
    return;
  }
  resetView();
  state.id = id;
  state.info = info;
  rememberSession({ id, agent: info.agent });
  sessionStorage.setItem(CURRENT_KEY, id);

  $("main").classList.remove("fresh");
  $("welcome").hidden = true;
  $("new-controls").hidden = true;
  $("options").hidden = true;
  $("topbar").hidden = false;
  $("s-title").textContent = (state.agents[info.agent] || {}).display_name || info.agent;
  renderInfo();
  setStatus(info.status);
  $("input").focus();

  const es = new EventSource(`${sessionPath(id)}/events?after=0`);
  for (const type of EVENT_TYPES) {
    es.addEventListener(type, (e) => {
      if (state.es !== es) return;
      let event;
      try { event = JSON.parse(e.data); } catch (_) { return; }
      accept(event);
    });
  }
  es.onopen = () => setConn("live");
  es.onerror = () => setConn(es.readyState === EventSource.CLOSED ? "" : "reconnecting");
  state.es = es;
}

function closeStream() {
  if (state.es) {
    state.es.close();
    state.es = null;
  }
  setConn("");
}

function setConn(s) {
  const c = $("conn");
  c.className = `conn ${s === "live" ? "on" : s ? "warn" : ""}`;
  c.title = s ? `Event stream: ${s}` : "Event stream: closed";
}

async function refreshInfo() {
  if (!state.id) return;
  try {
    state.info = await api("GET", sessionPath(state.id));
    renderInfo();
  } catch (err) {
    showError(err);
  }
}

function setStatus(status) {
  state.status = status;
  showLoading(status === "running");
  $("input").disabled = status === "closed";
  setSendButton();
  renderInfo();
}

// The loading bar sits at the bottom of the conversation while the agent works.
function showLoading(on) {
  const bar = $("loading");
  if (bar.hidden === !on) return;
  bar.hidden = !on;
  if (on) {
    const s = $("scroll");
    if (s.scrollHeight - s.scrollTop - s.clientHeight < 160) s.scrollTop = s.scrollHeight;
  }
}

function setSendButton() {
  const b = $("send");
  const running = state.status === "running";
  b.textContent = running ? "■" : "↑";
  b.classList.toggle("stop", running);
  b.setAttribute("aria-label", running ? "Stop" : "Send");
  b.disabled = state.status === "closed";
}

// ---- events -----------------------------------------------------------------

// accept handles each event once. EventSource reconnects replay from the
// original position, so events at or below the last seq are skipped.
function accept(e) {
  if (typeof e.seq === "number") {
    if (e.seq <= state.lastSeq) return;
    state.lastSeq = e.seq;
  }
  state.events.push(e);
  $("ev-count").textContent = String(state.events.length);
  const turn = trackTurn(e);
  render(e);
  if (turn) renderTurnMeta(turn);
  addListRow(e);
  if (e.type === "status") {
    if (["running", "idle", "closed"].includes(e.status)) setStatus(e.status);
    if (e.status === "idle") refreshInfo();
    if (e.status === "closed") closeStream();
  }
}

function eventText(e) {
  switch (e.type) {
    case "status":
      return [e.status, e.error, e.text].filter(Boolean).join(" · ");
    case "permission_request":
      return e.text || summarizeInput(e.input) || "";
    case "permission_response":
      return [e.status, e.text].filter(Boolean).join(" · ");
    case "usage":
      return e.usage ? usageText(e.usage) : "";
    default:
      return e.text || "";
  }
}

function usageText(u) {
  return `${u.input_tokens || 0} in · ${u.output_tokens || 0} out` + (u.cached_tokens ? ` · ${u.cached_tokens} cached` : "");
}

// group merges consecutive text and thinking deltas.
function group(events) {
  const out = [];
  for (const e of events) {
    const last = out[out.length - 1];
    if (last && GROUPABLE.has(e.type) && last.type === e.type) {
      last.events.push(e);
      last.text += e.text || "";
    } else {
      out.push({ type: e.type, events: [e], text: eventText(e) });
    }
  }
  return out;
}

function groupValue(g) {
  if (g.events.length === 1) return g.events[0];
  return { type: g.type, count: g.events.length, text: g.text, events: g.events };
}

function groupLabel(g) {
  const a = g.events[0];
  const b = g.events[g.events.length - 1];
  return g.events.length > 1 ? `#${a.seq}–${b.seq} ${g.type} (${g.events.length} deltas)` : `#${a.seq} ${a.type}`;
}

// eventRow renders a group as a compact row: offset, type and text.
function eventRow(g, start) {
  const row = el("button", `ev-row t-${g.type}`);
  row.type = "button";
  const t = Date.parse(g.events[0].time);
  row.append(
    el("span", "ev-t", start !== null && isFinite(t) ? `+${dur(t - start)}` : ""),
    el("span", `ev-type b-${g.type}`, g.type + (g.events.length > 1 ? ` ×${g.events.length}` : "")),
    el("span", "ev-text", clip(g.text, 160)),
  );
  row.addEventListener("click", () => showDetail(g));
  return row;
}

// ---- turns: one per input, with timings --------------------------------------

function trackTurn(e) {
  const t = Date.parse(e.time);
  if (e.type === "status" && e.status === "running") {
    const turn = { n: state.turns.length + 1, input: e.text || "", start: t, ttfe: null, ttft: null,
      total: null, status: "running", usage: null, error: "", events: [e], meta: null, open: false };
    state.turns.push(turn);
    return turn;
  }
  const turn = state.turns[state.turns.length - 1];
  if (!turn || turn.total !== null) return null;
  turn.events.push(e);
  if (e.type === "status" && ["completed", "failed", "canceled"].includes(e.status)) {
    turn.total = t - turn.start;
    turn.status = e.status;
    turn.usage = e.usage || null;
    turn.error = e.error || "";
  } else if (e.type !== "status" && e.type !== "permission_response") {
    if (turn.ttfe === null) turn.ttfe = t - turn.start;
    if (turn.ttft === null && e.type === "text") turn.ttft = t - turn.start;
  }
  renderInputs();
  return turn;
}

// renderTurnMeta shows a turn's timings under its answer; clicking it
// expands the events behind the turn.
function renderTurnMeta(turn) {
  if (!turn.meta) {
    const box = el("div", "turn-meta");
    const line = el("button", "meta-line");
    line.type = "button";
    line.addEventListener("click", () => {
      turn.open = !turn.open;
      renderTurnMeta(turn);
    });
    box.append(line, el("div", "timeline"));
    turn.meta = append(box);
  }
  // Keep the meta line below everything the turn rendered so far.
  if (turn.meta.nextSibling) $("transcript").appendChild(turn.meta);
  const line = turn.meta.firstChild;
  const parts = [];
  if (turn.status === "running") parts.push("working");
  else parts.push(dur(turn.total));
  if (turn.ttft !== null) parts.push(`first token ${dur(turn.ttft)}`);
  else if (turn.ttfe !== null) parts.push(`first event ${dur(turn.ttfe)}`);
  if (turn.usage) parts.push(`${turn.usage.input_tokens || 0} → ${turn.usage.output_tokens || 0} tokens`);
  parts.push(`${turn.events.length} events`);
  line.textContent = parts.join(" · ");
  line.className = `meta-line st-${turn.status}${turn.open ? " open" : ""}`;
  line.title = "Show the events behind this turn";
  const tl = turn.meta.lastChild;
  tl.hidden = !turn.open;
  if (turn.open) tl.replaceChildren(...group(turn.events).map((g) => eventRow(g, turn.start)));
}

// ---- transcript rendering ---------------------------------------------------------

function append(node) {
  const s = $("scroll");
  const nearBottom = s.scrollHeight - s.scrollTop - s.clientHeight < 120;
  $("transcript").appendChild(node);
  if (nearBottom) s.scrollTop = s.scrollHeight;
  return node;
}

// Agent messages keep their raw text and are re-rendered (as Markdown when
// they look like Markdown) at most once per animation frame while streaming.
const rawText = new WeakMap();
const dirty = new Set();

function setAgentText(msg, text) {
  rawText.set(msg, text);
  if (dirty.size === 0) requestAnimationFrame(flushAgentText);
  dirty.add(msg);
}

function agentText(msg) {
  return rawText.get(msg) || "";
}

function flushAgentText() {
  const s = $("scroll");
  const nearBottom = s.scrollHeight - s.scrollTop - s.clientHeight < 120;
  for (const msg of dirty) {
    const text = agentText(msg);
    if (Markdown.looksLikeMarkdown(text)) {
      msg.classList.add("md");
      msg.replaceChildren(Markdown.render(text));
    } else {
      msg.classList.remove("md");
      msg.textContent = text;
    }
  }
  dirty.clear();
  if (nearBottom) s.scrollTop = s.scrollHeight;
}

function agentMessage() {
  if (!state.agentMsg) state.agentMsg = append(el("div", "msg agent"));
  return state.agentMsg;
}

function render(e) {
  switch (e.type) {
    case "status":
      renderStatus(e);
      break;
    case "text":
      state.thinking = null;
      setAgentText(agentMessage(), agentText(agentMessage()) + (e.text || ""));
      break;
    case "thinking":
      if (!state.thinking) {
        const d = el("details", "thinking");
        d.appendChild(el("summary", "", "Thinking"));
        state.thinking = d.appendChild(el("pre"));
        append(d);
      }
      state.thinking.textContent += e.text || "";
      break;
    case "tool_use":
      state.thinking = null;
      state.agentMsg = null; // text after a tool call starts a new message
      renderTool(e);
      break;
    case "tool_result":
      if (state.tool) {
        state.tool.classList.add("done");
        state.tool = null;
      }
      break;
    case "result":
      // The final answer is authoritative; replace streamed text with it.
      if (e.text) setAgentText(agentMessage(), e.text);
      break;
    case "error":
      append(el("div", "note error", e.text || "Error"));
      break;
    case "permission_request":
      renderPermission(e);
      break;
    case "permission_response":
      resolvePermission(e.id, e.status, e.text);
      break;
  }
}

function renderStatus(e) {
  switch (e.status) {
    case "running":
      state.agentMsg = null;
      state.thinking = null;
      state.tool = null;
      append(el("div", "msg user", e.text || ""));
      break;
    case "completed":
      if (e.text && (!state.agentMsg || !agentText(state.agentMsg))) setAgentText(agentMessage(), e.text);
      break;
    case "failed":
    case "canceled":
      append(el("div", "note error", e.error ? `${e.status}: ${e.error}` : e.status));
      break;
    case "closed":
      append(el("div", "note", "Session closed"));
      break;
  }
}

// A tool call is a quiet one-liner that expands into the event behind it.
function renderTool(e) {
  const d = el("details", "tool");
  const s = el("summary");
  s.append(el("span", "tool-name", e.tool || "tool"));
  if (e.text) s.append(el("code", "tool-arg", clip(e.text, 200)));
  d.appendChild(s);
  d.addEventListener("toggle", () => {
    if (d.open && d.childNodes.length === 1) {
      const pre = el("pre", "json");
      pre.appendChild(highlightJSON(e.raw !== undefined ? e.raw : e));
      d.appendChild(pre);
    }
  });
  state.tool = append(d);
}

function renderPermission(e) {
  const card = el("div", "permission");
  card.appendChild(el("div", "title", `Allow ${e.tool || "tool"}?`));
  const summary = e.text || summarizeInput(e.input);
  if (summary) card.appendChild(el("code", "summary", summary));
  if (e.input) {
    const d = el("details", "perm-input");
    d.appendChild(el("summary", "", "Arguments"));
    const pre = el("pre", "json");
    pre.appendChild(highlightJSON(e.input));
    d.appendChild(pre);
    card.appendChild(d);
  }
  const actions = el("div", "actions");
  const allow = el("button", "primary", "Allow");
  const deny = el("button", "", "Deny");
  allow.type = deny.type = "button";
  allow.addEventListener("click", () => answerPermission(e.id, "allow", card));
  deny.addEventListener("click", () => answerPermission(e.id, "deny", card));
  actions.append(allow, deny);
  card.appendChild(actions);
  state.permissions.set(e.id, card);
  append(card);
}

// summarizeInput picks the human-readable part of a tool's arguments.
function summarizeInput(input) {
  if (!input || typeof input !== "object") return "";
  for (const key of ["command", "CommandLine", "cmd", "file_path", "AbsolutePath", "TargetFile", "path", "url", "pattern", "query", "description"]) {
    if (typeof input[key] === "string" && input[key].trim()) return input[key];
  }
  return "";
}

async function answerPermission(id, decision, card) {
  for (const b of card.querySelectorAll("button")) b.disabled = true;
  try {
    await api("POST", `${sessionPath(state.id)}/permission`, { id, decision });
  } catch (err) {
    for (const b of card.querySelectorAll("button")) b.disabled = false;
    showError(err);
  }
}

function resolvePermission(id, status, message) {
  const card = state.permissions.get(id);
  if (!card) return;
  const actions = card.querySelector(".actions");
  if (actions) actions.remove();
  const decision = el("div", `decision ${status}`);
  if (status === "allowed") {
    decision.append(checkIcon());
    decision.title = "Allowed";
  } else {
    decision.append("Denied");
  }
  if (message) decision.append(` · ${message}`);
  card.appendChild(decision);
}

// ---- inspector ----------------------------------------------------------------

function setInspector(open) {
  $("inspector").hidden = !open;
  $("inspector-toggle").classList.toggle("active", open);
  localStorage.setItem(INSPECTOR_KEY, open ? "1" : "0");
}

function renderInfo() {
  const dl = $("session-info");
  dl.replaceChildren();
  const info = state.info;
  $("s-meta").textContent = info ? `${info.permission_mode}${info.model ? " · " + info.model : ""}` : "";
  $("refresh").hidden = !info;
  if (!info) {
    dl.append(el("dt", "", "No session"), el("dd", "", ""));
    return;
  }
  const add = (k, v, cls) => dl.append(el("dt", "", k), el("dd", cls || "", v === "" || v == null ? "–" : String(v)));
  add("id", info.id, "mono");
  add("agent", info.agent);
  add("status", state.status || info.status, `st-${state.status || info.status}`);
  add("permission_mode", info.permission_mode);
  add("model", info.model || "default");
  add("workdir", info.workdir, "mono");
  if ((info.mcp_servers || []).length) add("mcp_servers", info.mcp_servers.join(", "));
  if ((info.env || []).length) add("env", info.env.join(", "));
  add("created", info.created_at && new Date(info.created_at).toLocaleString());
  add("updated", info.updated_at && new Date(info.updated_at).toLocaleString());
  if (info.last_result && info.last_result.usage) add("last usage", usageText(info.last_result.usage));
}

function renderInputs() {
  const body = $("inputs");
  body.replaceChildren();
  if (state.turns.length === 0) {
    const tr = el("tr");
    const td = el("td", "dim", "No inputs yet");
    td.colSpan = 6;
    tr.appendChild(td);
    body.appendChild(tr);
    return;
  }
  for (const t of state.turns) {
    const tr = el("tr");
    tr.title = `${t.input}${t.error ? "\n\nerror: " + t.error : ""}`;
    const u = t.usage;
    tr.append(
      el("td", "dim", String(t.n)),
      el("td", `st-${t.status}`, t.status),
      el("td", "num", dur(t.ttfe)),
      el("td", "num", dur(t.ttft)),
      el("td", "num", t.total === null ? "…" : dur(t.total)),
      el("td", "num", u ? `${u.input_tokens || 0}→${u.output_tokens || 0}` : "–"),
    );
    tr.addEventListener("click", () => {
      t.open = true;
      renderTurnMeta(t);
      t.meta.scrollIntoView({ block: "center", behavior: "smooth" });
    });
    body.appendChild(tr);
  }
}

function addListRow(e) {
  const list = state.list;
  const turn = state.turns[state.turns.length - 1];
  const start = turn ? turn.start : null;
  if (list.last && GROUPABLE.has(e.type) && list.last.g.type === e.type) {
    const g = list.last.g;
    g.events.push(e);
    g.text += e.text || "";
    const fresh = eventRow(g, list.last.start);
    list.last.row.replaceWith(fresh);
    list.last.row = fresh;
  } else {
    const g = { type: e.type, events: [e], text: eventText(e) };
    list.last = { g, row: eventRow(g, start), start };
    $("event-list").appendChild(list.last.row);
  }
  filterRow(list.last.row, list.last.g);
  const box = $("event-list");
  if (box.scrollHeight - box.scrollTop - box.clientHeight < 80) box.scrollTop = box.scrollHeight;
}

function filterRow(row, g) {
  const q = $("filter-text").value.trim().toLowerCase();
  row.hidden = state.typesOff.has(g.type) ||
    (q !== "" && !`${g.type} ${g.events[0].tool || ""} ${g.text}`.toLowerCase().includes(q));
}

function rebuildList() {
  state.list = { last: null };
  $("event-list").replaceChildren();
  // Offsets are relative to the input each event belongs to.
  let start = null;
  for (const e of state.events) {
    if (e.type === "status" && e.status === "running") start = Date.parse(e.time);
    const list = state.list;
    if (list.last && GROUPABLE.has(e.type) && list.last.g.type === e.type) {
      list.last.g.events.push(e);
      list.last.g.text += e.text || "";
    } else {
      if (list.last) {
        const row = eventRow(list.last.g, list.last.start);
        filterRow(row, list.last.g);
        $("event-list").appendChild(row);
      }
      list.last = { g: { type: e.type, events: [e], text: eventText(e) }, row: null, start };
    }
  }
  if (state.list.last) {
    const row = eventRow(state.list.last.g, state.list.last.start);
    filterRow(row, state.list.last.g);
    $("event-list").appendChild(row);
    state.list.last.row = row;
  }
}

function renderTypeFilter() {
  const box = $("type-filter");
  for (const type of EVENT_TYPES) {
    const b = el("button", `chip b-${type}`, type);
    b.type = "button";
    b.addEventListener("click", () => {
      if (state.typesOff.has(type)) state.typesOff.delete(type); else state.typesOff.add(type);
      b.classList.toggle("off", state.typesOff.has(type));
      rebuildList();
    });
    box.appendChild(b);
  }
}

let detailValue = null;
function showDetail(g) {
  setInspector(true);
  detailValue = groupValue(g);
  $("sel-label").textContent = groupLabel(g);
  $("event-json").replaceChildren(highlightJSON(detailValue));
  $("event-detail").hidden = false;
  $("event-detail").scrollIntoView({ block: "nearest", behavior: "smooth" });
}

function closeDetail() {
  detailValue = null;
  $("event-detail").hidden = true;
}

// ---- actions ----------------------------------------------------------------

// request returns the path and body the composer would send.
function request(mode) {
  const body = { input: $("input").value, mode };
  if (state.id) return { path: sessionPath(state.id), body };
  body.agent = $("agent").value;
  body.permission_mode = $("permission-mode").value;
  if ($("workdir").value.trim()) body.workdir = $("workdir").value.trim();
  if ($("model").value.trim()) body.model = $("model").value.trim();
  const id = $("session-id").value.trim();
  return { path: id ? sessionPath(id) : "/v1/sessions", body };
}

function curl() {
  const { path, body } = request("stream");
  const q = (s) => `'${s.replace(/'/g, `'\\''`)}'`;
  return `curl -sN -X POST ${q(location.origin + path)} -H 'Content-Type: application/json' -d ${q(JSON.stringify(body))}`;
}

async function submit(ev) {
  ev.preventDefault();
  if (state.status === "running") {
    cancelInput();
    return;
  }
  const input = $("input");
  if (!input.value.trim()) return;
  showError(null);
  $("send").disabled = true;
  const { path, body } = request("background");
  try {
    const res = await api("POST", path, body);
    input.value = "";
    if (!state.id) {
      $("session-id").value = "";
      rememberSession({ id: res.session_id, agent: body.agent, title: clip(body.input, 60) });
      await openSession(res.session_id);
    }
  } catch (err) {
    showError(err);
  } finally {
    autoGrow();
    setSendButton();
  }
}

async function cancelInput() {
  try {
    await api("POST", `${sessionPath(state.id)}/cancel`, {});
  } catch (err) {
    showError(err);
  }
}

// Delete asks for a second click instead of a native confirm dialog.
let deleteArmed = null;
async function deleteSession() {
  const button = $("delete");
  if (!deleteArmed) {
    $("delete-label").hidden = false;
    button.title = "Click again to delete";
    button.classList.add("armed");
    deleteArmed = setTimeout(disarmDelete, 5000);
    return;
  }
  disarmDelete();
  const id = state.id;
  try {
    await api("DELETE", sessionPath(id));
  } catch (err) {
    if (err.status !== 404) {
      showError(err);
      return;
    }
  }
  forgetSession(id);
  newChat();
}

function disarmDelete() {
  clearTimeout(deleteArmed);
  deleteArmed = null;
  $("delete-label").hidden = true;
  $("delete").title = "Delete session";
  $("delete").classList.remove("armed");
}

// ---- wiring ---------------------------------------------------------------------

document.addEventListener("DOMContentLoaded", () => {
  renderTypeFilter();
  setInspector(localStorage.getItem(INSPECTOR_KEY) === "1");
  $("composer").addEventListener("submit", submit);
  $("new-chat").addEventListener("click", newChat);
  $("agent").addEventListener("change", syncPermissionMode);
  $("permission-mode").addEventListener("change", (ev) => { state.permissionChoice = ev.target.value; syncPermissionMode(); });
  $("delete").addEventListener("click", deleteSession);
  $("options-toggle").addEventListener("click", () => { $("options").hidden = !$("options").hidden; });
  $("copy-curl").addEventListener("click", (ev) => copy(curl(), ev.currentTarget));
  $("inspector-toggle").addEventListener("click", () => setInspector($("inspector").hidden));
  $("inspector-close").addEventListener("click", () => setInspector(false));
  $("refresh").addEventListener("click", refreshInfo);
  $("filter-text").addEventListener("input", rebuildList);
  $("detail-close").addEventListener("click", closeDetail);
  $("copy-event").addEventListener("click", (ev) => {
    if (detailValue) copy(JSON.stringify(detailValue, null, 2), ev.currentTarget);
  });

  const input = $("input");
  input.addEventListener("input", autoGrow);
  // Enter sends, Shift+Enter adds a new line. The line break is blocked both
  // on keydown and at insertion time (beforeinput), since some input paths
  // still insert it after a cancelled keydown.
  let sendingAt = 0;
  input.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) {
      ev.preventDefault();
      sendingAt = performance.now();
      $("composer").requestSubmit();
    }
  });
  input.addEventListener("beforeinput", (ev) => {
    const lineBreak = ev.inputType === "insertLineBreak" || ev.inputType === "insertParagraph" ||
      (ev.inputType === "insertText" && ev.data === "\n");
    if (lineBreak && performance.now() - sendingAt < 1000) ev.preventDefault();
  });

  const resumeId = sessionStorage.getItem(CURRENT_KEY); // newChat clears it
  renderSessions();
  newChat();
  loadServer();
  loadAgents().then(() => { if (resumeId) openSession(resumeId); });
});
