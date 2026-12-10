"use strict";

// uniharness web UI: a minimal chat that can show what happens inside a session.
// Every turn carries its timings and token usage and expands into the
// events behind it; the inspector shows the session's configuration, the
// per-input timings and the full event log, including the agent's raw
// output. Talks to the uniharness API on the same origin. All content is
// rendered with textContent; nothing is ever inserted as HTML.

const $ = (id) => document.getElementById(id);

const EVENT_TYPES = [
  "status", "text", "thinking", "tool_use", "tool_result", "usage",
  "result", "error", "permission_request", "permission_response",
];
const GROUPABLE = new Set(["text", "thinking"]);
const STORAGE_KEY = "uniharness.sessions.v2";   // [{id, agent, title}] in localStorage
const INSPECTOR_KEY = "uniharness.inspector.open";   // "1" open, "0" closed, unset: default
const CURRENT_KEY = "uniharness.current";       // open session id, per tab
const AGENT_KEY = "uniharness.agent";           // agent last picked in the composer

const state = {
  agents: {},              // name -> /v1/agents entry
  permissionChoice: "ask",
  id: null,                // open session id, or null for a new session
  info: null,              // last GET /v1/sessions/{id}
  status: null,
  es: null,
  lastSeq: 0,
  events: [],              // every event of the open session, raw included
  turns: [],               // one per input, see startTurn
  agentMsg: null,          // agent message being streamed
  thinking: null,          // thinking block being streamed
  tool: null,              // last tool call, until its result arrives
  turnAgent: null,         // agent of the latest input, to mark switches
  permissions: new Map(),  // permission id -> card
  queues: new Map(),       // session id -> requests waiting for the session to be idle
  flushing: false,         // a queued request is being sent
  list: { last: null },    // inspector event list (incrementally grouped)
  typeFilter: "",          // event type picked in the inspector; "" shows all
  typeCounts: {},          // event type -> number of events in the open session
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
    $("workdir").textContent = h.workdir || "";
    $("workdir").hidden = !h.workdir;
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
      const row = el("div", a.available ? "on" : "off", a.display_name);
      row.title = `${a.name}\n${a.binary || "not installed"}`;
      list.appendChild(row);
    }
    pickDefaultAgent();
    syncPermissionMode();
    renderSessions();
  } catch (err) {
    list.replaceChildren(el("div", "off", `Agents unavailable: ${err.message}`));
  }
}

// syncPermissionMode shows the chosen permission mode in the picker.
function syncPermissionMode() {
  const picker = $("permission-mode");
  picker.value = state.permissionChoice;
  picker.parentElement.dataset.mode = picker.value;
}

// pickDefaultAgent selects the agent for a new session: the one picked last
// time if it is still available, otherwise the first available one.
function pickDefaultAgent() {
  const select = $("agent");
  const usable = [...select.options].filter((o) => !o.disabled);
  const last = usable.find((o) => o.value === localStorage.getItem(AGENT_KEY));
  if (last || usable[0]) select.value = (last || usable[0]).value;
}

function agentName(id) {
  return (state.agents[id] || {}).display_name || id;
}

// showSessionControls leaves only the agent picker in the composer of an
// open session: another agent can take over, the other settings are fixed.
function showSessionControls(open) {
  $("new-controls").hidden = false;
  $("permission-mode").parentElement.hidden = open;
  $("options-toggle").hidden = open;
  if (open) $("options").hidden = true;
  setCompactButton();
  $("agent").parentElement.title = open ? "Agent for the next message. Another agent takes over with the conversation so far." : "Agent";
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
    b.appendChild(el("span", "s-title", s.title || s.id));
    b.addEventListener("click", () => openSession(s.id));
    const li = el("li", s.id === state.id ? "active" : "");
    li.append(b, deleteButton(s.id));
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
  state.turnAgent = null;
  state.permissions.clear();
  state.list = { last: null };
  state.typeCounts = {};
  renderTypeFilter();
  $("transcript").replaceChildren();
  $("event-list").replaceChildren();
  $("ev-count").textContent = "0";
  closeDetail();
  renderInputs();
  showError(null);
  $("queue").hidden = true; // drawn again once a session is open
}

function newSession() {
  resetView();
  state.id = null;
  state.info = null;
  state.status = null;
  sessionStorage.removeItem(CURRENT_KEY);
  showLoading(false);
  $("main").classList.add("fresh");
  $("welcome").hidden = false;
  showSessionControls(false);
  pickDefaultAgent(); // an open session had set the picker to its own agent
  syncPermissionMode();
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
  showSessionControls(true);
  $("agent").value = info.agent;
  renderQueue();
  renderInfo();
  setStatus(info.status);
  $("input").focus();

  const es = new EventSource(`${sessionPath(id)}/events?since=0`);
  for (const type of EVENT_TYPES) {
    es.addEventListener(type, (e) => {
      if (state.es !== es) return;
      let event;
      try { event = JSON.parse(e.data); } catch (_) { return; }
      accept(event);
    });
  }
  state.es = es;
}

function closeStream() {
  if (state.es) {
    state.es.close();
    state.es = null;
  }
}

async function refreshInfo() {
  if (!state.id) return;
  try {
    state.info = await api("GET", sessionPath(state.id));
    rememberSession({ id: state.id, agent: state.info.agent }); // it may have switched
    renderSessions();
    renderInfo();
    renderQueue();
  } catch (err) {
    showError(err);
  }
}

// The Compact button is there for an open session and works while it is idle.
function setCompactButton() {
  const b = $("compact");
  b.hidden = !state.id || state.status === "closed";
  b.disabled = state.status !== "idle";
}

// compact asks the agent to compact its conversation. Progress and the
// outcome arrive as events.
async function compact() {
  if (!state.id || state.status !== "idle") return;
  $("compact").disabled = true;
  try {
    await api("POST", `/v1/sessions/${encodeURIComponent(state.id)}/compactions`);
  } catch (err) {
    showError(err);
    setCompactButton();
  }
}

function setStatus(status) {
  state.status = status;
  showLoading(status === "running");
  $("input").disabled = status === "closed";
  $("input").placeholder = status === "running" ? "Queue a message for when the agent is done" : "Message an agent";
  setSendButton();
  setCompactButton();
  renderInfo();
  if (status === "closed") {
    state.queues.delete(state.id);
    renderQueue();
  }
  // Replayed events flip the status quickly; send once it settles on idle.
  if (status === "idle") setTimeout(sendQueued, 150);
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

// While the agent works, the button stops it when the box is empty and
// queues the message when there is one.
function setSendButton() {
  const b = $("send");
  const running = state.status === "running";
  const stop = running && !$("input").value.trim();
  b.textContent = stop ? "■" : "↑";
  b.classList.toggle("stop", stop);
  b.title = stop ? "Stop" : running ? "Queue" : "Send";
  b.setAttribute("aria-label", b.title);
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

// eventRow renders a group as one line: a dot in the type's colour, the
// type, what happened, and the time since the input started.
function eventRow(g, start) {
  const row = el("button", `ev-row t-${g.type}`);
  row.type = "button";
  const t = Date.parse(g.events[0].time);
  const what = [g.events[0].tool, clip(g.text, 160)].filter(Boolean).join(" · ");
  row.append(
    el("span", `ev-dot b-${g.type}`),
    el("span", "ev-type", g.type + (g.events.length > 1 ? ` ×${g.events.length}` : "")),
    el("span", "ev-text", what),
    el("span", "ev-t", start !== null && isFinite(t) ? `+${dur(t - start)}` : ""),
  );
  row.addEventListener("click", () => showDetail(g));
  return row;
}

// ---- turns: one per input, with timings --------------------------------------

function trackTurn(e) {
  const t = Date.parse(e.time);
  if (e.type === "status" && e.status === "running" && e.compaction) return null; // not an input
  if (e.type === "status" && e.status === "running") {
    // Events from before agents could switch carry no agent: it is the session's.
    const agent = e.agent || (state.info && state.info.agent) || "";
    const turn = { n: state.turns.length + 1, agent, input: e.text || "", start: t, ttfe: null, ttft: null,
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
  // Keep the meta line below everything the turn rendered so far. Only the
  // latest turn is still rendering; an earlier turn's line stays in place.
  const latest = turn === state.turns[state.turns.length - 1];
  if (latest && turn.meta.nextSibling) $("transcript").appendChild(turn.meta);
  const line = turn.meta.firstChild;
  const parts = [];
  if (turn.status === "running") parts.push("working");
  else parts.push(dur(turn.total));
  if (turn.ttft !== null) parts.push(`first token ${dur(turn.ttft)}`);
  else if (turn.ttfe !== null) parts.push(`first event ${dur(turn.ttfe)}`);
  if (turn.usage) parts.push(`${turn.usage.input_tokens || 0} → ${turn.usage.output_tokens || 0} tokens`);
  parts.push(`${turn.events.length} events`);
  // The line starts with who answered.
  if (turn.agent) line.replaceChildren(el("span", "meta-agent", agentName(turn.agent)), ` · ${parts.join(" · ")}`);
  else line.textContent = parts.join(" · ");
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
      if (e.compaction) {
        state.compactNote = append(el("div", "note", "Compacting the conversation…"));
        break;
      }
      append(el("div", "msg user", e.text || ""));
      // Another agent took over the session with this input.
      if (e.agent && state.turnAgent && e.agent !== state.turnAgent) {
        append(el("div", "note switch", `Switched to ${agentName(e.agent)}`));
      }
      if (e.agent) {
        state.turnAgent = e.agent;
        renderQueue();
      }
      break;
    case "completed":
      if (e.compaction) {
        if (state.compactNote) state.compactNote.textContent = "Conversation compacted";
        state.compactNote = null;
        break;
      }
      if (e.text && (!state.agentMsg || !agentText(state.agentMsg))) setAgentText(agentMessage(), e.text);
      break;
    case "failed":
    case "canceled":
      if (e.compaction && state.compactNote) state.compactNote.remove();
      state.compactNote = null;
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

// renderPermission shows a permission request as one row: the tool, what it
// wants to do, and the two answers. The full arguments are in the tool call
// above it and in the inspector.
function renderPermission(e) {
  const card = el("div", "permission");
  card.appendChild(el("span", "title", e.tool || "tool"));
  const hasInput = e.input && typeof e.input === "object" && Object.keys(e.input).length > 0;
  const summary = e.text || summarizeInput(e.input) || (hasInput ? JSON.stringify(e.input) : "");
  const what = el("code", "summary", summary);
  what.title = summary;
  card.appendChild(what);
  const actions = el("span", "actions");
  const deny = el("button", "", "Deny");
  const allow = el("button", "primary", "Allow");
  allow.type = deny.type = "button";
  allow.addEventListener("click", () => answerPermission(e.id, "allow", card));
  deny.addEventListener("click", () => answerPermission(e.id, "deny", card));
  actions.append(deny, allow);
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
  card.classList.add("resolved");
  const decision = el("span", `decision ${status}`);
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

function setInspector(open, remember = true) {
  $("inspector").hidden = !open;
  $("inspector-toggle").classList.toggle("active", open);
  document.body.classList.toggle("insp-open", open);
  if (remember) localStorage.setItem(INSPECTOR_KEY, open ? "1" : "0");
}

function renderInfo() {
  const dl = $("session-info");
  dl.replaceChildren();
  const info = state.info;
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
    tr.title = `${t.agent ? agentName(t.agent) + "\n\n" : ""}${t.input}${t.error ? "\n\nerror: " + t.error : ""}`;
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

// The event list has one row per event (text and thinking deltas are
// grouped) and a divider where each input starts. Offsets are relative to
// the input an event belongs to.
function addListRow(e) {
  const list = state.list;
  const box = $("event-list");
  countType(e.type);
  if (e.type === "status" && e.status === "running") {
    if (!e.compaction) list.turn = (list.turn || 0) + 1;
    list.start = Date.parse(e.time);
    box.appendChild(el("div", "ev-turn", e.compaction ? "Compaction" : `Input ${list.turn}`));
  }
  if (list.last && GROUPABLE.has(e.type) && list.last.g.type === e.type) {
    const g = list.last.g;
    g.events.push(e);
    g.text += e.text || "";
    const fresh = eventRow(g, list.last.start);
    list.last.row.replaceWith(fresh);
    list.last.row = fresh;
  } else {
    const g = { type: e.type, events: [e], text: eventText(e) };
    const start = list.start === undefined ? null : list.start;
    list.last = { g, row: eventRow(g, start), start };
    box.appendChild(list.last.row);
  }
  filterRow(list.last.row, list.last.g);
  if (box.scrollHeight - box.scrollTop - box.clientHeight < 80) box.scrollTop = box.scrollHeight;
}

function filterRow(row, g) {
  const q = $("filter-text").value.trim().toLowerCase();
  row.hidden = (state.typeFilter !== "" && state.typeFilter !== g.type) ||
    (q !== "" && !`${g.type} ${g.events[0].tool || ""} ${g.text}`.toLowerCase().includes(q));
}

// rebuildList redraws the list, for a changed filter. It groups first and
// builds each row once, so long runs of deltas stay cheap.
function rebuildList() {
  state.list = { last: null };
  const box = $("event-list");
  const filtered = state.typeFilter !== "" || $("filter-text").value.trim() !== "";
  box.classList.toggle("filtered", filtered);
  box.replaceChildren();
  const rows = [];
  let start = null;
  let turn = 0;
  let last = null;
  for (const e of state.events) {
    if (e.type === "status" && e.status === "running") {
      start = Date.parse(e.time);
      if (!e.compaction) turn++;
      rows.push(el("div", "ev-turn", e.compaction ? "Compaction" : `Input ${turn}`));
      last = null;
    }
    if (last && GROUPABLE.has(e.type) && last.g.type === e.type) {
      last.g.events.push(e);
      last.g.text += e.text || "";
    } else {
      last = { g: { type: e.type, events: [e], text: eventText(e) }, row: null, start };
      rows.push(last);
    }
  }
  for (const r of rows) {
    if (r instanceof Element) {
      box.appendChild(r);
      continue;
    }
    r.row = eventRow(r.g, r.start);
    filterRow(r.row, r.g);
    box.appendChild(r.row);
  }
  state.list = { last, turn, start: start === null ? undefined : start };
  box.scrollTop = box.scrollHeight;
}

// The type picker lists every event type with how many the session has.
function renderTypeFilter() {
  const sel = $("type-filter");
  sel.replaceChildren();
  const all = el("option", "", "All types");
  all.value = "";
  sel.appendChild(all);
  for (const type of EVENT_TYPES) {
    const o = el("option");
    o.value = type;
    sel.appendChild(o);
    labelType(type);
  }
  sel.value = state.typeFilter;
}

function labelType(type) {
  const o = $("type-filter").querySelector(`option[value="${type}"]`);
  if (!o) return;
  const n = state.typeCounts[type] || 0;
  o.textContent = n ? `${type} (${n})` : type;
}

function countType(type) {
  state.typeCounts[type] = (state.typeCounts[type] || 0) + 1;
  labelType(type);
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
  if (state.id) {
    // Naming another agent hands the session over to it.
    if (state.info && $("agent").value && $("agent").value !== state.info.agent) body.agent = $("agent").value;
    return { path: sessionPath(state.id), body };
  }
  body.agent = $("agent").value;
  body.permission_mode = $("permission-mode").value;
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
  const input = $("input");
  if (state.status === "running") {
    if (input.value.trim()) {
      // The session takes one input at a time: keep this one for later.
      // Record the chosen agent so an earlier queued switch does not change
      // who handles this message.
      const req = request("background");
      if ($("agent").value) req.body.agent = $("agent").value;
      queue(req);
      input.value = "";
      autoGrow();
      setSendButton();
    } else if (ev.submitter) {
      cancelInput(); // the stop button; Enter in an empty box does nothing
    }
    return;
  }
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

// ---- queue: messages typed while the agent works ---------------------------------

function queue(req) {
  const list = state.queues.get(state.id) || [];
  list.push(req);
  state.queues.set(state.id, list);
  renderQueue();
}

// renderQueue draws the queue as a panel on top of the message box: one row
// per message, in sending order, each with an edit and a remove button.
function renderQueue() {
  const box = $("queue");
  const list = state.queues.get(state.id) || [];
  box.hidden = list.length === 0;
  let prev = state.turnAgent || (state.info && state.info.agent) || "";
  const rows = [];
  list.forEach((req, i) => {
    const row = el("li");
    const text = el("span", "q-text", clip(req.body.input, 300));
    text.title = req.body.input;
    row.append(el("span", "q-n", String(i + 1)), text);
    // A message that hands the session to another agent says so.
    const agent = req.body.agent || prev;
    if (agent && prev && agent !== prev) row.appendChild(el("span", "q-agent", agentName(agent)));
    if (agent) prev = agent;
    const edit = el("button", "q-btn");
    edit.type = "button";
    edit.title = "Edit";
    edit.setAttribute("aria-label", "Edit queued message");
    edit.appendChild($("edit-icon").content.cloneNode(true));
    edit.addEventListener("click", () => editQueued(req));
    const remove = el("button", "q-btn", "✕");
    remove.type = "button";
    remove.title = "Remove from the queue";
    remove.setAttribute("aria-label", remove.title);
    remove.addEventListener("click", () => {
      unqueue(req);
      renderQueue();
    });
    row.append(edit, remove);
    rows.push(row);
  });
  const head = el("li", "q-head", list.length === 1 ? "1 queued message" : `${list.length} queued messages`);
  box.replaceChildren(head, ...rows);
}

function unqueue(req) {
  const list = state.queues.get(state.id) || [];
  const at = list.indexOf(req);
  if (at >= 0) list.splice(at, 1);
}

// editQueued takes a message out of the queue and puts it in the message
// box, with its agent. Sending it again adds it to the end of the queue.
function editQueued(req) {
  unqueue(req);
  renderQueue();
  const input = $("input");
  const draft = input.value.trim() ? input.value.replace(/\s+$/, "") + "\n\n" : ""; // keep what is being typed
  input.value = draft + req.body.input;
  if (req.body.agent && state.agents[req.body.agent]) $("agent").value = req.body.agent;
  autoGrow();
  setSendButton();
  input.focus();
  input.setSelectionRange(input.value.length, input.value.length);
}

// sendQueued sends the open session's next queued message once it is idle.
// The message after it goes out when that one is done.
async function sendQueued() {
  const id = state.id;
  const list = state.queues.get(id) || [];
  if (!id || state.status !== "idle" || state.flushing || list.length === 0) return;
  state.flushing = true;
  const req = list[0];
  try {
    await api("POST", req.path, req.body);
    list.shift();
  } catch (err) {
    // Still busy (another client got in first): keep it for the next idle.
    if (err.status !== 409) {
      list.shift();
      showError(new Error(`Queued message not sent: ${err.message}`));
    }
  } finally {
    state.flushing = false;
    if (state.id === id) renderQueue();
  }
}

async function cancelInput() {
  try {
    await api("POST", `${sessionPath(state.id)}/cancel`, {});
  } catch (err) {
    showError(err);
  }
}

// Delete asks for a second click instead of a native confirm dialog. The
// armed session is kept by id because the session list is re-rendered.
const deleteArmed = { id: null, timer: null };

function deleteButton(id) {
  const armed = deleteArmed.id === id;
  const b = el("button", `s-delete${armed ? " armed" : ""}`);
  b.type = "button";
  b.appendChild($("trash-icon").content.cloneNode(true));
  if (armed) b.appendChild(el("span", "label", "Delete?"));
  b.title = armed ? "Click again to delete" : "Delete session";
  b.setAttribute("aria-label", b.title);
  b.addEventListener("click", () => deleteSession(id));
  return b;
}

async function deleteSession(id) {
  if (deleteArmed.id !== id) {
    clearTimeout(deleteArmed.timer);
    deleteArmed.id = id;
    deleteArmed.timer = setTimeout(disarmDelete, 5000);
    renderSessions();
    return;
  }
  disarmDelete();
  try {
    await api("DELETE", sessionPath(id));
  } catch (err) {
    if (err.status !== 404) {
      showError(err);
      return;
    }
  }
  forgetSession(id);
  if (id === state.id) newSession(); else renderSessions();
}

function disarmDelete() {
  clearTimeout(deleteArmed.timer);
  deleteArmed.id = null;
  deleteArmed.timer = null;
  renderSessions();
}

// ---- wiring ---------------------------------------------------------------------

document.addEventListener("DOMContentLoaded", () => {
  renderTypeFilter();
  // Open by default, except where the inspector would cover the conversation
  // (see the 1100px breakpoint in style.css). The user's last choice wins.
  const saved = localStorage.getItem(INSPECTOR_KEY);
  setInspector(saved ? saved === "1" : window.matchMedia("(min-width: 1101px)").matches, false);
  $("composer").addEventListener("submit", submit);
  $("new-session").addEventListener("click", newSession);
  $("agent").addEventListener("change", (ev) => { localStorage.setItem(AGENT_KEY, ev.target.value); syncPermissionMode(); });
  $("permission-mode").addEventListener("change", (ev) => { state.permissionChoice = ev.target.value; syncPermissionMode(); });
  $("options-toggle").addEventListener("click", () => { $("options").hidden = !$("options").hidden; });
  $("compact").addEventListener("click", compact);
  $("copy-curl").addEventListener("click", (ev) => copy(curl(), ev.currentTarget));
  $("inspector-toggle").addEventListener("click", () => setInspector($("inspector").hidden));
  $("inspector-close").addEventListener("click", () => setInspector(false));
  // Escape backs out of a pending "Delete?"; Ctrl+N starts a new session.
  document.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && deleteArmed.id) disarmDelete();
    if (ev.ctrlKey && !ev.metaKey && !ev.altKey && !ev.shiftKey && ev.key.toLowerCase() === "n") {
      ev.preventDefault();
      newSession();
    }
  });
  $("refresh").addEventListener("click", refreshInfo);
  $("filter-text").addEventListener("input", rebuildList);
  $("type-filter").addEventListener("change", (ev) => { state.typeFilter = ev.target.value; rebuildList(); });
  $("detail-close").addEventListener("click", closeDetail);
  $("copy-event").addEventListener("click", (ev) => {
    if (detailValue) copy(JSON.stringify(detailValue, null, 2), ev.currentTarget);
  });

  // The conversation stays at its end when the area below it grows (the
  // queue appears, the message box gets taller), so nothing new is covered.
  const scroll = $("scroll");
  let atEnd = true;
  scroll.addEventListener("scroll", () => { atEnd = scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight < 120; });
  new ResizeObserver(() => { if (atEnd) scroll.scrollTop = scroll.scrollHeight; }).observe(scroll);

  const input = $("input");
  input.addEventListener("input", () => { autoGrow(); setSendButton(); });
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

  const resumeId = sessionStorage.getItem(CURRENT_KEY); // newSession clears it
  renderSessions();
  newSession();
  loadServer();
  loadAgents().then(() => { if (resumeId) openSession(resumeId); });
});
