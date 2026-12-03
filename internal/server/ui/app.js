"use strict";

// openh web UI. Talks to the openh API on the same origin. All content is
// rendered with textContent; nothing is ever inserted as HTML.

const $ = (id) => document.getElementById(id);

const EVENT_TYPES = [
  "status", "text", "thinking", "tool_use", "tool_result",
  "result", "error", "permission_request", "permission_response",
];
const STORAGE_KEY = "openh.sessions.v2";
// Per-tab state in sessionStorage, so a reload can resume where it left off.
const CURRENT_KEY = "openh.current";
const VIEW_PREFIX = "openh.view.";
const VIEW_MAX_EVENTS = 2000;

const state = {
  id: null,          // open session id, or null for a new chat
  agentNames: {},    // agent id -> display name
  agentApprovals: {}, // agent id -> supports permission_mode "ask"
  permissionChoice: "ask", // permission mode the user picked
  status: null,
  es: null,          // EventSource for the open session
  lastSeq: 0,        // highest event seq rendered
  agentMsg: null,    // agent message being streamed
  thinking: null,    // thinking block being streamed
  permissions: new Map(), // permission id -> card
  seen: [],          // events rendered for the open session (without raw)
};

// ---- helpers -------------------------------------------------------------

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

function autoGrow() {
  const t = $("input");
  t.style.height = "auto";
  t.style.height = `${Math.min(t.scrollHeight, 200)}px`;
}

// ---- sidebar: sessions this browser knows about --------------------------
// Stored in localStorage: [{id, agent, title}]. No secrets are stored.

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
    const li = el("li");
    const b = el("button", s.id === state.id ? "active" : "", s.title || s.id);
    b.type = "button";
    b.title = `${state.agentNames[s.agent] || s.agent || ""} · ${s.id}`;
    b.addEventListener("click", () => openSession(s.id));
    li.appendChild(b);
    list.appendChild(li);
  }
}

// ---- agents ---------------------------------------------------------------

async function loadAgents() {
  const select = $("agent");
  const list = $("agents");
  try {
    const data = await api("GET", "/v1/agents");
    select.replaceChildren();
    list.replaceChildren();
    for (const a of data.agents || []) {
      state.agentNames[a.name] = a.display_name;
      state.agentApprovals[a.name] = !!(a.capabilities && a.capabilities.approvals);
      const opt = el("option", "", a.available ? a.display_name : `${a.display_name} (not installed)`);
      opt.value = a.name;
      opt.disabled = !a.available;
      select.appendChild(opt);
      list.appendChild(el("div", a.available ? "on" : "off", a.display_name));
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
// agent: "Ask me" (the default) needs an agent that supports approvals, so
// for others it is disabled and the picker falls back to "Accept edits". The
// user's own choice comes back when they switch to an agent that supports it.
function syncPermissionMode() {
  const picker = $("permission-mode");
  const approvals = state.agentApprovals[$("agent").value] !== false;
  const ask = [...picker.options].find((o) => o.value === "ask");
  ask.disabled = !approvals;
  picker.value = state.permissionChoice === "ask" && !approvals ? "accept_edits" : state.permissionChoice;
}

// ---- views ------------------------------------------------------------------

function newChat() {
  closeStream();
  state.id = null;
  state.status = null;
  sessionStorage.removeItem(CURRENT_KEY);
  showLoading(false);
  $("main").classList.add("fresh");
  $("topbar").hidden = true;
  $("welcome").hidden = false;
  $("new-controls").hidden = false;
  $("transcript").replaceChildren();
  showError(null);
  setSendButton();
  renderSessions();
  $("input").disabled = false;
  $("input").focus();
}

// openSession shows a session. With resume, events this tab already rendered
// are restored from sessionStorage and the stream continues after the last
// seq; otherwise the whole event log is replayed.
async function openSession(id, resume = false) {
  let info;
  try {
    info = await api("GET", sessionPath(id));
  } catch (err) {
    if (err.status === 404) forgetSession(id);
    showError(new Error(`${id}: ${err.message}`));
    return;
  }
  closeStream();
  state.id = id;
  state.lastSeq = 0;
  state.agentMsg = null;
  state.thinking = null;
  state.permissions.clear();
  state.seen = [];
  rememberSession({ id, agent: info.agent });
  sessionStorage.setItem(CURRENT_KEY, id);

  $("main").classList.remove("fresh");
  $("welcome").hidden = true;
  $("new-controls").hidden = true;
  $("options").hidden = true;
  $("topbar").hidden = false;
  $("s-title").textContent = state.agentNames[info.agent] || info.agent;
  $("s-title").title = `${id}\n${info.workdir}\npermissions: ${info.permission_mode}${info.model ? "\nmodel: " + info.model : ""}`;
  $("transcript").replaceChildren();
  showError(null);
  setStatus(info.status);
  $("input").focus();

  if (resume) {
    for (const event of loadView(id)) accept(event);
  }

  const es = new EventSource(`${sessionPath(id)}/events?after=${state.lastSeq}`);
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

// accept renders an event once. EventSource reconnects replay from the
// original position, so events at or below the last seq are skipped.
function accept(event) {
  if (typeof event.seq === "number") {
    if (event.seq <= state.lastSeq) return;
    state.lastSeq = event.seq;
  }
  const { raw, ...compact } = event; // raw agent output is not displayed
  state.seen.push(compact);
  saveViewSoon();
  render(compact);
}

// ---- per-tab view cache (sessionStorage) ------------------------------------

let saveTimer = null;
function saveViewSoon() {
  if (saveTimer) return;
  saveTimer = setTimeout(() => {
    saveTimer = null;
    if (!state.id) return;
    try {
      sessionStorage.setItem(VIEW_PREFIX + state.id,
        JSON.stringify({ events: state.seen.slice(-VIEW_MAX_EVENTS) }));
    } catch (_) {
      sessionStorage.removeItem(VIEW_PREFIX + state.id); // over quota: replay next time
    }
  }, 300);
}

function loadView(id) {
  try {
    const v = JSON.parse(sessionStorage.getItem(VIEW_PREFIX + id) || "null");
    if (v && Array.isArray(v.events)) return v.events.filter((e) => e && typeof e.seq === "number");
  } catch (_) { /* corrupt: replay from the start */ }
  return [];
}

function dropView(id) {
  sessionStorage.removeItem(VIEW_PREFIX + id);
  if (sessionStorage.getItem(CURRENT_KEY) === id) sessionStorage.removeItem(CURRENT_KEY);
}

// resumeOnLoad reopens the session this tab had open if its input is still
// running, continuing from the last event the tab saw.
async function resumeOnLoad(id) {
  if (!id) return;
  try {
    const info = await api("GET", sessionPath(id));
    if (info.status === "running") {
      await openSession(id, true);
      return;
    }
  } catch (err) {
    if (err.status === 404) forgetSession(id);
  }
  dropView(id); // finished (or gone): start fresh next time
}

function closeStream() {
  if (state.es) {
    state.es.close();
    state.es = null;
  }
}

function setStatus(status) {
  state.status = status;
  const label = { running: "", idle: "", closed: "Closed" }[status];
  $("s-status").textContent = label === undefined ? status : label;
  showLoading(status === "running");
  $("input").disabled = status === "closed";
  setSendButton();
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

// ---- actions ----------------------------------------------------------------

async function submit(ev) {
  ev.preventDefault();
  if (state.status === "running") {
    cancelInput();
    return;
  }
  const input = $("input");
  const text = input.value;
  if (!text.trim()) return;
  showError(null);
  $("send").disabled = true;
  try {
    if (state.id) {
      await api("POST", sessionPath(state.id), { input: text, mode: "background" });
      input.value = "";
    } else {
      const body = {
        agent: $("agent").value,
        input: text,
        mode: "background",
        permission_mode: $("permission-mode").value,
      };
      if ($("workdir").value.trim()) body.workdir = $("workdir").value.trim();
      if ($("model").value.trim()) body.model = $("model").value.trim();
      const id = $("session-id").value.trim();
      const res = await api("POST", id ? sessionPath(id) : "/v1/sessions", body);
      input.value = "";
      $("session-id").value = "";
      rememberSession({ id: res.session_id, agent: body.agent, title: text.trim().slice(0, 60) });
      await openSession(res.session_id);
      input.value = "";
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
    $("delete-label").hidden = false; // second click deletes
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
  dropView(id);
  newChat();
}

function disarmDelete() {
  clearTimeout(deleteArmed);
  deleteArmed = null;
  $("delete-label").hidden = true;
  $("delete").title = "Delete session";
  $("delete").classList.remove("armed");
}

// ---- transcript rendering -------------------------------------------------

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
    case "tool_use": {
      state.thinking = null;
      state.agentMsg = null; // text after a tool call starts a new message
      const n = el("div", "note", `Using ${e.tool || "a tool"}`);
      if (e.text) {
        n.appendChild(document.createTextNode(" · "));
        n.appendChild(el("code", "", e.text));
      }
      append(n);
      break;
    }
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
      append(el("div", "msg user", e.text || ""));
      setStatus("running");
      break;
    case "completed":
      if (e.text && (!state.agentMsg || !agentText(state.agentMsg))) setAgentText(agentMessage(), e.text);
      break;
    case "failed":
    case "canceled":
      append(el("div", "note error", e.error ? `${e.status}: ${e.error}` : e.status));
      break;
    case "idle":
      setStatus("idle");
      break;
    case "closed":
      setStatus("closed");
      append(el("div", "note", "Session closed"));
      closeStream();
      break;
  }
}

function renderPermission(e) {
  const card = el("div", "permission");
  card.appendChild(el("div", "title", `Allow ${e.tool || "tool"}?`));
  const summary = e.text || summarizeInput(e.input);
  if (summary) card.appendChild(el("code", "summary", summary));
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

// summarizeInput picks the human-readable part of a tool's arguments (the
// command, file or URL) instead of showing the raw JSON.
function summarizeInput(input) {
  if (!input || typeof input !== "object") return "";
  for (const key of ["command", "CommandLine", "cmd", "file_path", "path", "url", "pattern", "query", "description"]) {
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

function checkIcon() {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("width", "16");
  svg.setAttribute("height", "16");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "2.2");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("role", "img");
  svg.setAttribute("aria-label", "Allowed");
  const path = document.createElementNS(ns, "path");
  path.setAttribute("d", "M5 12.5l4.5 4.5L19 7.5");
  svg.append(path);
  return svg;
}

// ---- wiring ----------------------------------------------------------------

document.addEventListener("DOMContentLoaded", () => {
  $("composer").addEventListener("submit", submit);
  $("new-chat").addEventListener("click", newChat);
  $("agent").addEventListener("change", syncPermissionMode);
  $("permission-mode").addEventListener("change", (ev) => {
    state.permissionChoice = ev.target.value;
  });
  $("delete").addEventListener("click", deleteSession);
  $("options-toggle").addEventListener("click", () => {
    $("options").hidden = !$("options").hidden;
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
  // Read before newChat(), which clears it.
  const resumeId = sessionStorage.getItem(CURRENT_KEY);
  renderSessions();
  newChat();
  loadAgents().then(() => resumeOnLoad(resumeId));
});
