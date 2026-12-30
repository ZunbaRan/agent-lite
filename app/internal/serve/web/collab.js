// Agent Lite guest portal. Plain DOM, no dependencies, no network access
// other than this server. Every value from the server is written with
// textContent, never as HTML. The link's token is the only credential the
// page ever holds: it is taken out of the address, kept for this tab, and
// sent in a header of its own.
(function () {
  "use strict";

  var HEADER = "X-Collab-Token";
  var NAME_KEY = "agent-lite-collab-name";
  var STATUS = {
    queued: "排队中 queued", running: "进行中 running", ready: "待合入 ready", landing: "合入中 landing",
    landed: "已合入 landed", needs_rebase: "需重做 needs rebase", needs_decision: "待决定 needs decision", failed: "失败 failed"
  };

  var parts = location.pathname.replace(/\/+$/, "").split("/");
  var projectId = decodeURIComponent(parts[parts.length - 1] || "");
  var TOKEN_KEY = "agent-lite-collab-token:" + projectId;
  var base = "/collab/" + encodeURIComponent(projectId) + "/api/";

  var state = null;      // the last answer of /api/state
  var messages = [];     // room messages, oldest first
  var runs = {};         // task run id → run
  var lastSeq = 0;
  var runsAt = 0;
  var stopped = false;   // the link stopped working
  var openFile = "";

  function $(id) { return document.getElementById(id); }

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) { n.className = cls; }
    if (text !== undefined && text !== null) { n.textContent = String(text); }
    return n;
  }

  function clear(node) { while (node.firstChild) { node.removeChild(node.firstChild); } }

  // ---------- The token and the name ----------

  function takeToken() {
    var q = new URLSearchParams(location.search);
    var t = q.get("token");
    if (t) {
      try { sessionStorage.setItem(TOKEN_KEY, t); } catch (e) { /* private mode: keep the address as it is */ return t; }
      q.delete("token");
      var rest = q.toString();
      history.replaceState(null, "", location.pathname + (rest ? "?" + rest : ""));
      return t;
    }
    try { return sessionStorage.getItem(TOKEN_KEY) || ""; } catch (e2) { return ""; }
  }
  var token = takeToken();

  function myName() {
    try { return localStorage.getItem(NAME_KEY) || ""; } catch (e) { return ""; }
  }

  function setName(name) {
    name = String(name || "").replace(/\s+/g, " ").trim().slice(0, 24);
    try { localStorage.setItem(NAME_KEY, name); } catch (e) { /* not kept */ }
    $("rename").textContent = name || "访客 Guest";
    return name;
  }

  function askName(then) {
    var dlg = $("name-dialog");
    $("name-input").value = myName();
    var form = $("name-form");
    form.onsubmit = function (ev) {
      ev.preventDefault();
      setName($("name-input").value);
      if (dlg.close) { dlg.close(); } else { dlg.removeAttribute("open"); }
      if (then) { then(); }
    };
    if (dlg.showModal) { dlg.showModal(); } else { dlg.setAttribute("open", ""); }
    $("name-input").focus();
  }

  function randomKey() {
    var bytes = new Uint8Array(9);
    crypto.getRandomValues(bytes);
    return Array.prototype.map.call(bytes, function (b) { return ("0" + b.toString(16)).slice(-2); }).join("");
  }

  // ---------- Talking to the server ----------

  function notice(text, isError) {
    var n = $("notice");
    if (!text) { n.hidden = true; return; }
    n.textContent = text;
    n.className = isError ? "notice error" : "notice";
    n.hidden = false;
  }

  function live(on) { $("live").className = "dot " + (on ? "on" : "off"); }

  // api resolves with the envelope's data, or rejects with an Error that
  // carries the HTTP status.
  function api(method, what, body) {
    var headers = { "Accept": "application/json" };
    headers[HEADER] = token;
    if (body !== undefined) { headers["Content-Type"] = "application/json"; }
    return fetch(base + what, {
      method: method,
      headers: headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      cache: "no-store",
      credentials: "omit",
      referrerPolicy: "no-referrer"
    }).then(function (res) {
      return res.json().catch(function () { return null; }).then(function (env) {
        if (res.ok && env && env.ok) { return env.data; }
        var err = new Error((env && env.error && env.error.message) || ("HTTP " + res.status));
        err.status = res.status;
        throw err;
      });
    });
  }

  // gone shows the closed door: the link is wrong, expired, replaced, or the
  // project moved away.
  function gone(err) {
    stopped = true;
    $("app").hidden = true;
    $("tabs").hidden = true;
    $("role").hidden = true;
    $("rename").hidden = true;
    notice("");
    if (err && err.status === 410) {
      $("gate-title").textContent = "这个项目已经搬走了";
      $("gate-text").textContent = "它现在在另一台服务器上，请向项目所有者要一个新的链接。 This project moved to another server; ask its owner for a new link.";
    }
    $("gate").hidden = false;
    live(false);
  }

  function failed(err) {
    if (err && (err.status === 403 || err.status === 404 || err.status === 410 || err.status === 401)) {
      gone(err);
      return true;
    }
    return false;
  }

  // ---------- Text ----------

  function when(iso) {
    var d = new Date(iso);
    if (isNaN(d.getTime()) || d.getFullYear() < 2000) { return ""; }
    var now = new Date();
    var hm = ("0" + d.getHours()).slice(-2) + ":" + ("0" + d.getMinutes()).slice(-2);
    if (d.toDateString() === now.toDateString()) { return hm; }
    return (d.getMonth() + 1) + "/" + d.getDate() + " " + hm;
  }

  function size(n) {
    if (n < 1024) { return n + " B"; }
    if (n < 1048576) { return (n / 1024).toFixed(n < 10240 ? 1 : 0) + " KB"; }
    return (n / 1048576).toFixed(1) + " MB";
  }

  // withMentions writes text into node, marking @mentions.
  function withMentions(node, text) {
    var re = /(^|[^A-Za-z0-9_.@-])(@thing:[A-Za-z0-9._-]+|@[A-Za-z0-9_.-]+)/g;
    var at = 0;
    var m;
    while ((m = re.exec(text)) !== null) {
      var start = m.index + m[1].length;
      var raw = m[2].replace(/[.-]+$/, "");
      if (raw.length < 2) { continue; }
      if (start > at) { node.appendChild(document.createTextNode(text.slice(at, start))); }
      node.appendChild(el("span", /^@agent$/i.test(raw) ? "mention agent" : "mention", raw));
      at = start + raw.length;
      re.lastIndex = at;
    }
    if (at < text.length) { node.appendChild(document.createTextNode(text.slice(at))); }
  }

  // inline writes a line with `code` and **bold** marked, as nodes.
  function inline(node, text) {
    var re = /(`[^`\n]+`|\*\*[^*\n]+\*\*)/g;
    var at = 0;
    var m;
    while ((m = re.exec(text)) !== null) {
      if (m.index > at) { node.appendChild(document.createTextNode(text.slice(at, m.index))); }
      if (m[0].charAt(0) === "`") {
        node.appendChild(el("code", "", m[0].slice(1, -1)));
      } else {
        node.appendChild(el("strong", "", m[0].slice(2, -2)));
      }
      at = m.index + m[0].length;
    }
    if (at < text.length) { node.appendChild(document.createTextNode(text.slice(at))); }
  }

  // markdown renders the small part of Markdown a project page uses:
  // headings, lists, fenced code and paragraphs. It builds nodes; nothing in
  // the text can become markup.
  function markdown(root, text) {
    clear(root);
    var lines = String(text || "").replace(/\r\n/g, "\n").split("\n");
    var list = null;
    var para = null;
    var code = null;
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i];
      if (code) {
        if (/^\s*```/.test(line)) { code = null; } else { code.textContent += (code.textContent ? "\n" : "") + line; }
        continue;
      }
      if (/^\s*```/.test(line)) { code = el("pre"); root.appendChild(code); list = null; para = null; continue; }
      var h = /^(#{1,6})\s+(.*)$/.exec(line);
      if (h) {
        var head = el("h3", h[1].length === 1 ? "h1" : "");
        inline(head, h[2]);
        root.appendChild(head);
        list = null; para = null;
        continue;
      }
      var li = /^\s*(?:[-*+]|\d+[.)])\s+(.*)$/.exec(line);
      if (li) {
        if (!list) { list = el("ul"); root.appendChild(list); }
        var item = el("li");
        inline(item, li[1]);
        list.appendChild(item);
        para = null;
        continue;
      }
      if (!line.trim()) { list = null; para = null; continue; }
      if (!para) { para = el("p"); root.appendChild(para); list = null; } else { para.appendChild(document.createTextNode(" ")); }
      inline(para, line.trim());
    }
    if (!root.firstChild) { root.appendChild(el("p", "empty", "（空） Nothing here yet.")); }
  }

  // ---------- Rendering ----------

  function runCard(run) {
    var card = el("div", "run");
    var head = el("div", "run-head");
    head.appendChild(el("span", "run-title", run.title || "Task"));
    head.appendChild(el("span", "status " + run.status, STATUS[run.status] || run.status));
    card.appendChild(head);
    var meta = [];
    if (run.requested_by) { meta.push(run.requested_by); }
    if (run.runner_node) { meta.push("⚙ " + run.runner_node); }
    if (run.touches && run.touches.length) { meta.push(run.touches.slice(0, 3).join(", ") + (run.touches.length > 3 ? " …" : "")); }
    var t = when(run.updated_at);
    if (t) { meta.push(t); }
    if (meta.length) { card.appendChild(el("div", "run-meta", meta.join(" · "))); }
    if (run.summary) { card.appendChild(el("div", "run-summary", run.summary)); }
    (run.overlap_warnings || []).slice(0, 2).forEach(function (w) { card.appendChild(el("div", "run-warn", "⚠ " + w)); });
    return card;
  }

  function renderRuns() {
    var box = $("runs");
    clear(box);
    var active = Object.keys(runs).map(function (id) { return runs[id]; }).filter(function (r) {
      return r.status !== "landed" && r.status !== "failed";
    }).sort(function (a, b) { return a.created_at < b.created_at ? 1 : -1; });
    active.forEach(function (r) { box.appendChild(runCard(r)); });
    box.hidden = active.length === 0;
  }

  function renderMessages(stick) {
    var box = $("messages");
    var nearEnd = stick || box.scrollHeight - box.scrollTop - box.clientHeight < 80;
    clear(box);
    if (!messages.length) {
      box.appendChild(el("p", "empty", "还没有消息。 @agent 可以请智能体开始干活。 No messages yet."));
    }
    var me = myName();
    messages.forEach(function (m) {
      var mine = m.author_kind === "guest" && me && m.display_name === me;
      var row = el("div", "msg" + (mine ? " mine" : "") + (m.author_kind === "agent" ? " agent" : ""));
      var head = el("div", "msg-head", (m.display_name || m.author) + " · " + when(m.created_at));
      if (m.author_kind === "agent") { head.appendChild(el("span", "kind", "agent")); }
      if (m.author_kind === "guest") { head.appendChild(el("span", "kind", "访客 guest")); }
      row.appendChild(head);
      var body = el("div", "msg-body");
      withMentions(body, m.body || "");
      row.appendChild(body);
      if (m.task_run_id && runs[m.task_run_id]) { row.appendChild(runCard(runs[m.task_run_id])); }
      box.appendChild(row);
    });
    if (nearEnd) { box.scrollTop = box.scrollHeight; }
  }

  function renderFiles() {
    var list = $("files");
    clear(list);
    var files = (state && state.files) || [];
    $("file-count").textContent = files.length ? String(files.length) : "";
    if (!files.length) { list.appendChild(el("li", "empty", "还没有共享文件。 No shared files yet.")); }
    files.forEach(function (f) {
      var li = el("li");
      var b = el("button", "file-link", f.path);
      b.type = "button";
      b.title = f.summary || f.path;
      b.addEventListener("click", function () { showFile(f.path); });
      li.appendChild(b);
      li.appendChild(el("span", "file-meta", size(f.size) + (f.updated_by ? " · " + f.updated_by : "")));
      list.appendChild(li);
    });
  }

  function showFile(path) {
    openFile = path;
    $("viewer").hidden = false;
    $("viewer-path").textContent = path;
    $("viewer-download").hidden = true;
    var body = $("viewer-body");
    clear(body);
    body.appendChild(el("p", "empty", "读取中… Loading"));
    api("GET", "file?path=" + encodeURIComponent(path)).then(function (f) {
      if (openFile !== path) { return; }
      clear(body);
      if (f.binary) {
        body.appendChild(el("p", "empty", "这个文件不是文本（" + size(f.size) + "），可以下载查看。 Not a text file."));
      } else if (/\.(md|markdown)$/i.test(path)) {
        markdown(body, f.text);
      } else {
        body.appendChild(el("pre", "", f.text));
      }
      if (f.truncated) { body.appendChild(el("p", "empty", "文件较大，只显示了开头。 Truncated.")); }
      // A download is fetched with the token in its header and handed to
      // the browser as a blob: the token never goes into a link.
      var a = $("viewer-download");
      a.hidden = false;
      a.onclick = function (ev) {
        ev.preventDefault();
        var headers = {};
        headers[HEADER] = token;
        fetch(base + "file?download=1&path=" + encodeURIComponent(path), { headers: headers, cache: "no-store", credentials: "omit" })
          .then(function (res) { if (!res.ok) { throw new Error("HTTP " + res.status); } return res.blob(); })
          .then(function (blob) {
            var url = URL.createObjectURL(blob);
            var link = el("a");
            link.href = url;
            link.download = path.split("/").pop();
            document.body.appendChild(link);
            link.click();
            link.remove();
            setTimeout(function () { URL.revokeObjectURL(url); }, 4000);
          }).catch(function (e) { notice("下载失败 Download failed: " + e.message, true); });
      };
    }).catch(function (e) {
      if (failed(e)) { return; }
      clear(body);
      body.appendChild(el("p", "empty", "读不了这个文件。 " + e.message));
    });
  }

  function renderTodos() {
    var list = $("todos");
    clear(list);
    var todos = (state && state.todos) || [];
    var open = todos.filter(function (t) { return !t.done; }).length;
    $("todo-count").textContent = todos.length ? open + " / " + todos.length : "";
    if (!todos.length) { list.appendChild(el("li", "empty", "没有待办。 No todos.")); }
    todos.slice().sort(function (a, b) { return (a.done ? 1 : 0) - (b.done ? 1 : 0); }).forEach(function (t) {
      var li = el("li", t.done ? "done" : "");
      var label = el("label");
      var box = el("input");
      box.type = "checkbox";
      box.checked = !!t.done;
      box.disabled = !state.can_edit;
      box.addEventListener("change", function () {
        box.disabled = true;
        api("POST", "todos", { op: box.checked ? "done" : "reopen", id: t.id, key: randomKey(), name: myName() })
          .then(refresh).catch(function (e) { if (!failed(e)) { notice(e.message, true); refresh(); } });
      });
      label.appendChild(box);
      label.appendChild(el("span", "", t.title));
      li.appendChild(label);
      if (t.assignee) { li.appendChild(el("span", "work-meta", t.assignee)); }
      list.appendChild(li);
    });
  }

  function renderWork() {
    var list = $("work");
    clear(list);
    var items = (state && state.work_items) || [];
    $("work-count").textContent = items.length ? String(items.length) : "";
    if (!items.length) { list.appendChild(el("li", "empty", "没有人在占用工作项。 Nothing claimed.")); }
    items.forEach(function (w) {
      var li = el("li");
      li.appendChild(el("span", "status " + (w.status === "claimed" ? "running" : w.status === "done" ? "landed" : "queued"), w.status));
      li.appendChild(el("span", "work-title", w.title));
      if (w.claimed_by) { li.appendChild(el("span", "work-meta", w.claimed_by)); }
      list.appendChild(li);
    });
  }

  function renderMembers() {
    var list = $("members");
    clear(list);
    var chips = $("mentions");
    clear(chips);
    function chip(text, cls) {
      var b = el("button", "chip" + (cls ? " " + cls : ""), text);
      b.type = "button";
      b.addEventListener("click", function () { insert(text + " "); });
      chips.appendChild(b);
    }
    chip("@agent", "agent");
    ((state && state.members) || []).forEach(function (m) {
      var li = el("li");
      li.appendChild(el("span", "dot" + (m.online ? " on" : "")));
      li.appendChild(el("span", "", m.display_name || m.handle));
      li.appendChild(el("span", "handle", "@" + m.handle + " · " + m.role));
      list.appendChild(li);
      chip("@" + m.handle);
    });
  }

  function insert(text) {
    var box = $("draft");
    var at = box.selectionStart === undefined ? box.value.length : box.selectionStart;
    var before = box.value.slice(0, at);
    if (before && !/\s$/.test(before)) { text = " " + text; }
    box.value = before + text + box.value.slice(box.selectionEnd === undefined ? at : box.selectionEnd);
    box.focus();
    box.selectionStart = box.selectionEnd = before.length + text.length;
  }

  function renderState() {
    document.title = state.title + " · Agent Lite";
    $("title").textContent = state.title;
    var sub = [state.server_name || "Agent Lite"];
    var exp = when(state.expires_at);
    if (exp) { sub.push("链接有效至 until " + exp); }
    $("subtitle").textContent = sub.join(" · ");
    var role = $("role");
    role.textContent = state.can_edit ? "可协作 editor" : "只读 viewer";
    role.className = "pill " + (state.can_edit ? "editor" : "viewer");
    role.hidden = false;
    $("rename").hidden = !state.can_edit;
    $("description").textContent = state.description || "";
    $("description").hidden = !state.description;
    markdown($("overview"), state.overview);
    renderFiles();
    renderTodos();
    renderWork();
    renderMembers();
    // A viewer's link shows the room and cannot write to it; the server
    // refuses the same requests.
    $("composer").hidden = !state.can_edit;
    $("readonly").hidden = state.can_edit;
    $("todo-form").hidden = !state.can_edit;
    $("draft").disabled = !state.can_edit;
    $("send").disabled = !state.can_edit;
  }

  function takeRuns(list, at) {
    if (list) {
      runs = {};
      list.forEach(function (r) { runs[r.id] = r; });
    }
    if (at) { runsAt = at; }
  }

  // ---------- Loading and polling ----------

  function refresh() {
    return api("GET", "state").then(function (st) {
      state = st;
      takeRuns(st.task_runs, st.runs_at);
      renderState();
      renderRuns();
      renderMessages(false);
      live(true);
    });
  }

  function poll(wait) {
    if (stopped) { return; }
    var q = "chat?after=" + lastSeq + "&runs=" + runsAt + (wait ? "&wait=20" : "");
    api("GET", q).then(function (res) {
      live(true);
      var fresh = (res.messages || []).filter(function (m) { return m.seq > lastSeq; });
      if (fresh.length) {
        messages = messages.concat(fresh).slice(-500);
        lastSeq = fresh[fresh.length - 1].seq;
      }
      var runsChanged = !!res.task_runs;
      takeRuns(res.task_runs, res.runs_at);
      if (fresh.length || runsChanged) {
        renderRuns();
        renderMessages(false);
      }
      if (runsChanged) { refresh().catch(function () {}); } // the board follows the runs
      setTimeout(function () { poll(true); }, fresh.length || runsChanged ? 150 : 600);
    }).catch(function (e) {
      if (failed(e)) { return; }
      live(false);
      setTimeout(function () { poll(false); }, e.status === 429 ? 15000 : 4000);
    });
  }

  function send() {
    var box = $("draft");
    var text = box.value.trim();
    if (!text || !state || !state.can_edit) { return; }
    if (!myName()) { askName(send); return; }
    $("send").disabled = true;
    api("POST", "chat", { body: text, name: myName() }).then(function (res) {
      box.value = "";
      $("send").disabled = false;
      notice("");
      if (res.task_run) { runs[res.task_run.id] = res.task_run; renderRuns(); }
      if (res.message && res.message.seq > lastSeq) {
        messages.push(res.message);
        lastSeq = res.message.seq;
      }
      renderMessages(true);
      box.focus();
    }).catch(function (e) {
      $("send").disabled = false;
      if (!failed(e)) { notice(e.message, true); }
    });
  }

  function wire() {
    $("composer").addEventListener("submit", function (ev) { ev.preventDefault(); send(); });
    $("draft").addEventListener("keydown", function (ev) {
      if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) { ev.preventDefault(); send(); }
    });
    $("rename").addEventListener("click", function () { askName(function () { renderMessages(false); }); });
    $("viewer-close").addEventListener("click", function () { openFile = ""; $("viewer").hidden = true; });
    $("todo-form").addEventListener("submit", function (ev) {
      ev.preventDefault();
      var input = $("todo-title");
      var title = input.value.trim();
      if (!title) { return; }
      api("POST", "todos", { op: "add", title: title, key: randomKey(), name: myName() }).then(function () {
        input.value = "";
        return refresh();
      }).catch(function (e) { if (!failed(e)) { notice(e.message, true); } });
    });
    Array.prototype.forEach.call(document.querySelectorAll(".tab"), function (tab) {
      tab.addEventListener("click", function () {
        Array.prototype.forEach.call(document.querySelectorAll(".tab"), function (t) { t.classList.toggle("on", t === tab); });
        Array.prototype.forEach.call(document.querySelectorAll(".pane"), function (p) {
          p.classList.toggle("on", p.id === tab.getAttribute("data-pane"));
        });
      });
    });
    // Files and todos change without a word in the room: look now and then,
    // and when the tab comes back.
    setInterval(function () { if (!stopped && !document.hidden) { refresh().catch(function () {}); } }, 20000);
    document.addEventListener("visibilitychange", function () {
      if (!stopped && !document.hidden) { refresh().catch(function () {}); }
    });
  }

  function start() {
    setName(myName());
    if (!token || !projectId) { gone(null); return; }
    refresh().then(function () {
      $("app").hidden = false;
      $("tabs").hidden = false;
      wire();
      poll(false);
    }).catch(function (e) {
      if (failed(e)) { return; }
      live(false);
      notice("连接不上服务器，正在重试… Cannot reach the server, retrying. (" + e.message + ")", true);
      setTimeout(start, 4000);
    });
  }

  start();
})();
