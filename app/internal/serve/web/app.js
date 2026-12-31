// Agent Lite team server console. Plain DOM, no dependencies, no network
// access other than this server. Every value from the server is written with
// textContent, never as HTML.
(function () {
  "use strict";

  var TOKEN_KEY = "agent-lite-server-token";
  var DEVICE_KEY = "agent-lite-web-device";
  var me = null;
  var info = null;
  var refreshTimer = null;
  var managing = ""; // uid of the account whose controls are open
  var loginMode = true; // the sign-in card shows the account form, not the code form
  var adminTab = "admin"; // "admin" (Global Super Admin) | "space" (My Workspace)
  var initialAdminPwActive = false;
  var open = null; // the synced thread on screen: { id, seq, timer, node, busy }

  function $(id) { return document.getElementById(id); }

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) { n.className = cls; }
    if (text !== undefined && text !== null) { n.textContent = String(text); }
    return n;
  }

  function clear(node) { if (node) { while (node.firstChild) { node.removeChild(node.firstChild); } } }

  function token() { return sessionStorage.getItem(TOKEN_KEY) || ""; }

  function deviceId() {
    var id = localStorage.getItem(DEVICE_KEY);
    if (!id) {
      var bytes = new Uint8Array(12);
      crypto.getRandomValues(bytes);
      id = "d-web-" + Array.prototype.map.call(bytes, function (b) {
        return ("0" + b.toString(16)).slice(-2);
      }).join("");
      localStorage.setItem(DEVICE_KEY, id);
    }
    return id;
  }

  function notice(text, isError) {
    var n = $("notice");
    if (!text) { n.hidden = true; return; }
    n.textContent = text;
    n.className = isError ? "notice error" : "notice";
    n.hidden = false;
  }

  function api(method, path, body, noAuth) {
    var headers = { "Accept": "application/json" };
    if (body !== undefined) { headers["Content-Type"] = "application/json"; }
    if (!noAuth && token()) { headers["Authorization"] = "Bearer " + token(); }
    return fetch(path, {
      method: method,
      headers: headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      cache: "no-store"
    }).then(function (resp) {
      return resp.json().catch(function () { return null; }).then(function (env) {
        if (env && env.ok) { return env.data; }
        var err = new Error(env && env.error && env.error.message ? env.error.message : "Request failed (HTTP " + resp.status + ")");
        err.status = resp.status;
        err.code = env && env.error ? env.error.code : "";
        throw err;
      });
    });
  }

  function fail(err) {
    if (err && err.status === 401 && token()) {
      signOut("You were signed out: " + err.message);
      return;
    }
    notice(err && err.message ? err.message : String(err), true);
  }

  function fmtTime(value) {
    if (!value) { return ""; }
    var d = new Date(value);
    if (isNaN(d.getTime()) || d.getFullYear() < 2000) { return "never"; }
    return d.toLocaleString();
  }

  function fmtBytes(bytes) {
    var n = Number(bytes) || 0;
    if (n < 1024) { return n + " B"; }
    if (n < 1024 * 1024) { return (n / 1024).toFixed(1) + " KB"; }
    if (n < 1024 * 1024 * 1024) { return (n / (1024 * 1024)).toFixed(1) + " MB"; }
    return (n / (1024 * 1024 * 1024)).toFixed(2) + " GB";
  }

  function fmtUptime(sec) {
    var s = Number(sec) || 0;
    if (s < 60) { return s + "s"; }
    if (s < 3600) { return Math.floor(s / 60) + "m"; }
    if (s < 86400) { return Math.floor(s / 3600) + "h " + Math.floor((s % 3600) / 60) + "m"; }
    return Math.floor(s / 86400) + "d " + Math.floor((s % 86400) / 3600) + "h";
  }

  function copyButton(text, label) {
    var b = el("button", "btn small", label || "Copy");
    b.type = "button";
    b.addEventListener("click", function () {
      var done = function () {
        b.textContent = "Copied";
        setTimeout(function () { b.textContent = label || "Copy"; }, 1500);
      };
      if (navigator.clipboard && window.isSecureContext) {
        navigator.clipboard.writeText(text).then(done, function () { fallbackCopy(text, done); });
      } else {
        fallbackCopy(text, done);
      }
    });
    return b;
  }

  function fallbackCopy(text, done) {
    var ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    document.body.appendChild(ta);
    ta.select();
    try { if (document.execCommand("copy")) { done(); } } catch (e) { /* leave visible */ }
    document.body.removeChild(ta);
  }

  function emptyRow(list, text) {
    if (list) { list.appendChild(el("li", "empty", text)); }
  }

  // ---------- Signed out ----------

  function showSignIn() {
    me = null;
    closeThread();
    if (refreshTimer) { clearInterval(refreshTimer); refreshTimer = null; }
    $("app").hidden = true;
    $("me").hidden = true;
    $("init-pw-banner").hidden = true;
    initialAdminPwActive = false;
    managing = "";
    clear($("user-out"));
    $("user-out").hidden = true;
    ["user-form", "password-form", "init-pw-form", "login-form", "redeem-form"].forEach(function (id) { if ($(id)) { $(id).reset(); } });
    $("signin").hidden = false;
    var defaultToAccount = info && info.has_password_auth ? true : (info && info.needs_bootstrap ? false : loginMode);
    showSignInTab(defaultToAccount);
  }

  function showSignInTab(login) {
    loginMode = login;
    $("tab-login").setAttribute("aria-selected", String(login));
    $("tab-code").setAttribute("aria-selected", String(!login));
    $("login-form").hidden = !login;
    $("redeem-form").hidden = login;
    $("plain-http").hidden = window.isSecureContext;
    $("signin-hint").textContent = login
      ? "Sign in with @admin (Super Admin) or your personal @handle and password."
      : info && info.needs_bootstrap
        ? "Enter a bootstrap or invite code to bind a new account."
        : "Enter the invite code an admin gave you. A code works once.";
  }

  $("tab-login").addEventListener("click", function () { showSignInTab(true); });
  $("tab-code").addEventListener("click", function () { showSignInTab(false); });

  function signOut(message) {
    sessionStorage.removeItem(TOKEN_KEY);
    showSignIn();
    notice(message || "", !!message);
  }

  function loadInfo() {
    return api("GET", "/v2/info", undefined, true).then(function (data) {
      info = data;
      $("server-name").textContent = data.name || "Team Server";
      document.title = (data.name || "Team Server") + " · Agent Lite";
      $("server-sub").textContent = "Agent Lite team server · v" + (data.version || "");
    });
  }

  function signInWith(path, body, retried) {
    body.device_id = deviceId();
    body.device_name = "Web browser";
    body.platform = "web";
    body.app_version = info ? info.version : "";
    return api("POST", path, body, true).catch(function (err) {
      if (!retried && err.code === "invalid_arg" && /another user/.test(err.message)) {
        localStorage.removeItem(DEVICE_KEY);
        return signInWith(path, body, true);
      }
      throw err;
    });
  }

  function submitSignIn(form, path, body) {
    var button = form.querySelector("button[type=submit]");
    notice("");
    button.disabled = true;
    signInWith(path, body, false).then(function (res) {
      sessionStorage.setItem(TOKEN_KEY, res.token);
      form.reset();
      return loadInfo().then(enter);
    }).catch(fail).then(function () { button.disabled = false; });
  }

  $("login-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    submitSignIn($("login-form"), "/v2/auth/login", {
      handle: $("login-handle").value,
      password: $("login-password").value
    });
  });

  $("redeem-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    submitSignIn($("redeem-form"), "/v2/auth/redeem", {
      code: $("code").value,
      display_name: $("display-name").value,
      handle: $("handle").value,
      password: $("new-password").value
    });
  });

  $("token-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    notice("");
    sessionStorage.setItem(TOKEN_KEY, $("token").value.trim());
    $("token-form").reset();
    enter();
  });

  $("sign-out").addEventListener("click", function () { signOut(""); });

  // ---------- Admin vs Workspace perspective ----------

  function setPerspective(tab) {
    adminTab = tab;
    if (!me || me.role !== "admin") {
      $("admin-nav").hidden = true;
      $("admin-view").hidden = true;
      $("space-view").hidden = false;
      $("member-people-card").hidden = false;
      return;
    }
    $("admin-nav").hidden = false;
    $("member-people-card").hidden = true;
    var isAdminView = tab === "admin";
    $("view-admin-btn").setAttribute("aria-selected", String(isAdminView));
    $("view-space-btn").setAttribute("aria-selected", String(!isAdminView));
    $("admin-view").hidden = !isAdminView;
    $("space-view").hidden = isAdminView;
  }

  $("view-admin-btn").addEventListener("click", function () { setPerspective("admin"); });
  $("view-space-btn").addEventListener("click", function () { setPerspective("space"); });
  $("refresh-now-btn").addEventListener("click", function () { refresh(); });
  if ($("init-pw-form")) {
    $("init-pw-form").addEventListener("submit", function (ev) {
      ev.preventDefault();
      notice("");
      var pw = $("init-pw-input").value;
      if (!pw) { return; }
      api("POST", "/v2/auth/password", { new_password: pw }).then(function () {
        $("init-pw-form").reset();
        initialAdminPwActive = false;
        $("init-pw-banner").hidden = true;
        notice("Password saved.");
        loadUsers();
        loadAdminOverview();
      }).catch(fail);
    });
  }

  // ---------- Signed in ----------

  function enter() {
    return api("GET", "/v2/auth/whoami").then(function (who) {
      me = who;
      $("signin").hidden = true;
      $("app").hidden = false;
      $("me").hidden = false;
      $("me-name").textContent = who.display_name + " (@" + who.handle + ")";
      $("me-role").textContent = who.handle === "admin" ? "super admin" : who.role;
      $("admin").hidden = who.role !== "admin";
      $("user-form").hidden = who.role !== "admin";
      $("password-user").value = who.handle;
      $("devices-title").textContent = who.role === "admin" ? "All bound devices" : "My devices";
      // Built-in @admin defaults directly to the Global Super Admin console;
      // personal admins can flip between My Workspace and Server Admin in 1 click.
      setPerspective(who.role === "admin" && who.handle === "admin" ? "admin" : (who.role === "admin" ? adminTab : "space"));
      refresh();
      if (!refreshTimer) { refreshTimer = setInterval(refresh, 20000); }
    }).catch(function (err) {
      if (err.status === 401) { signOut("That token is not valid on this server."); return; }
      fail(err);
    });
  }

  function refresh() {
    if (!me) { return; }
    loadServer();
    loadUsers(true);
    loadWorkspace();
    loadCloudProjects();
    loadThreads();
    loadDevices();
    if (me.role === "admin") {
      loadAdminOverview();
      loadInvites();
    }
  }

  function loadServer() {
    loadInfo().then(function () {
      $("f-name").textContent = info.name;
      $("f-version").textContent = info.version;
      var urls = info.lan_urls && info.lan_urls.length ? info.lan_urls : [window.location.origin];
      $("f-urls").textContent = urls.join("  ·  ");
    }).catch(fail);
  }

  // ---------- Global Super Admin Overview ----------

  function addKpi(box, label, val, sub) {
    var tile = el("div", "kpi");
    tile.appendChild(el("span", "k-label", label));
    tile.appendChild(el("span", "k-val", String(val)));
    if (sub) { tile.appendChild(el("span", "k-sub", sub)); }
    box.appendChild(tile);
  }

  function loadAdminOverview() {
    api("GET", "/v2/admin/overview").then(function (ov) {
      if (!me || me.role !== "admin" || !ov) { return; }
      var s = ov.summary || {};
      initialAdminPwActive = !!(me.handle === "admin" && s.initial_password_active);
      $("init-pw-banner").hidden = !initialAdminPwActive;
      if (me.handle === "admin") {
        $("current-password-row").hidden = initialAdminPwActive;
        $("current-password").required = !initialAdminPwActive;
      }

      var kpis = $("admin-kpis");
      clear(kpis);
      addKpi(kpis, "Accounts", s.users_active + " active", s.users_online + " online · " + s.admins_total + " admins");
      addKpi(kpis, "Bound Devices", s.devices_active + " active", s.devices_total + " registered total");
      addKpi(kpis, "Team Projects", s.projects_total - (s.projects_archived || 0), s.project_files_total + " files · " + fmtBytes(s.project_bytes_total));
      addKpi(kpis, "Cloud Threads", s.threads_total, s.threads_running + " running · " + s.loaded_tenants + " loaded tenants");
      var sbx = s.server_shell && s.sandbox_active ? ("on (" + (s.sandbox_driver || "os") + ")") : "off (file-only)";
      addKpi(kpis, "Server Sandbox", sbx, "idle unload " + (s.idle_unload || "30m"));
      addKpi(kpis, "Server Storage", fmtBytes(s.data_dir_bytes), "uptime " + fmtUptime(s.uptime_seconds));

      // All Team Projects across the entire server
      var pList = $("admin-projects");
      clear(pList);
      var projects = ov.projects || [];
      $("admin-projects-count").textContent = String(projects.length);
      projects.forEach(function (p) {
        var li = el("li");
        var main = el("div", "grow");
        var titleText = (p.title || p.id) + (p.archived ? " (archived)" : "");
        main.appendChild(el("div", "", titleText));
        var creator = p.created_by_handle ? ("@" + p.created_by_handle) : p.created_by_uid;
        var metaLine = p.id + " · created by " + creator + " · " + p.member_count + " members · " +
          p.file_count + " files (" + fmtBytes(p.total_bytes) + ") · " + p.thread_count + " threads";
        if (p.pending_proposals > 0) { metaLine += " · " + p.pending_proposals + " pending proposals"; }
        metaLine += " · updated " + fmtTime(p.updated_at);
        main.appendChild(el("span", "sub", metaLine));
        if (p.members && p.members.length) {
          var badges = el("div", "badges");
          p.members.forEach(function (m) {
            badges.appendChild(el("span", "pill", "@" + (m.handle || m.uid) + " · " + m.role));
          });
          if (p.has_web_share) {
            badges.appendChild(el("span", "pill on", "guest /collab link"));
          }
          main.appendChild(badges);
        }
        li.appendChild(main);

        if (p.caller_role) {
          var openBtn = el("button", "btn small", "Open Cockpit");
          openBtn.type = "button";
          openBtn.addEventListener("click", function () {
            activeCloudProject = { id: p.id, title: p.title, kind: p.kind };
            setPerspective("space");
            loadCloudProjects();
            renderProjectCockpit();
          });
          li.appendChild(openBtn);
        } else if (!p.archived) {
          var joinBtn = el("button", "btn small", "Join & Open");
          joinBtn.type = "button";
          joinBtn.addEventListener("click", function () {
            if (!window.confirm("Join project \"" + (p.title || p.id) + "\" as an admin owner? This action is recorded in the server audit log.")) { return; }
            api("POST", "/v2/admin/projects/" + encodeURIComponent(p.id) + "/join", {}).then(function () {
              notice("Joined \"" + (p.title || p.id) + "\" as owner.");
              activeCloudProject = { id: p.id, title: p.title, kind: p.kind };
              setPerspective("space");
              refresh();
            }).catch(fail);
          });
          li.appendChild(joinBtn);
        }
        pList.appendChild(li);
      });
      if (!projects.length) {
        emptyRow(pList, "No shared Team Projects have been published to this server yet.");
      }

      // All Cloud & Synced Threads across the server
      var tList = $("admin-threads");
      clear(tList);
      var threads = ov.threads || [];
      $("admin-threads-count").textContent = String(threads.length);
      threads.forEach(function (t) {
        var li = el("li");
        var main = el("div", "grow");
        var runner = t.sync_mode === "device" ? "[Device] " : "[Cloud] ";
        main.appendChild(el("div", "", runner + (t.title || t.id)));
        var projInfo = t.anchor_project ? (" · project " + (t.project_title || t.anchor_project)) : "";
        main.appendChild(el("span", "sub", "@" + (t.owner_handle || t.uid) + " · " + t.kind + projInfo + " · seq " + t.last_seq + " · " + fmtTime(t.updated_at)));
        li.appendChild(main);
        li.appendChild(el("span", t.running ? "pill on" : "pill", t.running ? "working" : "idle"));
        tList.appendChild(li);
      });
      if (!threads.length) {
        emptyRow(tList, "No cloud or synced threads exist on this server yet.");
      }

      // Recent Security Audit Log
      var aList = $("admin-audit");
      clear(aList);
      var audits = ov.audit || [];
      audits.forEach(function (a) {
        var li = el("li");
        var actor = a.actor_handle ? ("@" + a.actor_handle) : (a.uid || "server");
        var main = el("span", "grow", a.action + "  ·  " + actor);
        var detail = a.target + (a.detail ? (" (" + a.detail + ")") : "") + " · " + fmtTime(a.at);
        main.appendChild(el("span", "sub", detail));
        li.appendChild(main);
        aList.appendChild(li);
      });
      if (!audits.length) {
        emptyRow(aList, "No audit events yet.");
      }
    }).catch(fail);
  }

  // ---------- Accounts & People ----------

  function manageRow(u) {
    var li = el("li", "manage");
    var url = "/v2/users/" + encodeURIComponent(u.uid);
    var button = function (cls, text, onClick) {
      var b = el("button", cls, text);
      b.type = "button";
      b.addEventListener("click", onClick);
      li.appendChild(b);
    };
    var toAdmin = u.role !== "admin";
    button("btn small", toAdmin ? "Make admin" : "Make member", function () {
      if (toAdmin && !window.confirm("Make @" + u.handle + " an admin? Admins manage every account of this server.")) { return; }
      api("PATCH", url, { role: toAdmin ? "admin" : "member" }).then(function () { loadUsers(); loadAdminOverview(); }).catch(fail);
    });
    var disable = u.status === "active";
    button(disable ? "btn small danger" : "btn small", disable ? "Disable" : "Enable", function () {
      if (disable && !window.confirm("Disable @" + u.handle + "? Their devices are signed out.")) { return; }
      api("PATCH", url, { status: disable ? "disabled" : "active" }).then(function () { loadUsers(); loadAdminOverview(); }).catch(fail);
    });
    var form = el("form", "inline grow");
    var label = el("label", "grow", "New password for @" + u.handle);
    var input = el("input");
    input.type = "password";
    input.required = true;
    input.minLength = 1;
    input.maxLength = 256;
    input.autocomplete = "new-password";
    label.appendChild(input);
    form.appendChild(label);
    var save = el("button", "btn small", "Reset password");
    save.type = "submit";
    form.appendChild(save);
    form.addEventListener("submit", function (ev) {
      ev.preventDefault();
      if (!window.confirm("Reset the password of @" + u.handle + "? All their devices are signed out.")) { return; }
      api("POST", "/v2/auth/password", { user: u.uid, new_password: input.value }).then(function () {
        managing = "";
        notice("Password of @" + u.handle + " reset.");
        loadUsers();
        loadDevices();
        loadAdminOverview();
      }).catch(fail);
    });
    li.appendChild(form);
    return li;
  }

  $("user-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    notice("");
    api("POST", "/v2/users", {
      handle: $("user-handle").value,
      display_name: $("user-name").value,
      role: $("user-role").value,
      password: $("user-password").value
    }).then(function (res) {
      $("user-form").reset();
      var out = $("user-out");
      clear(out);
      out.hidden = true;
      if (res.invite) { showCode(out, res.invite, true); }
      notice("Account @" + res.user.handle + " created." + (res.invite ? " Give them the code below for their first sign-in." : ""));
      loadUsers();
      loadAdminOverview();
    }).catch(fail);
  });

  $("password-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    notice("");
    api("POST", "/v2/auth/password", {
      current_password: $("current-password").value,
      new_password: $("own-password").value
    }).then(function () {
      $("password-form").reset();
      $("password-user").value = me ? me.handle : "";
      notice("Password saved.");
      loadUsers();
      if (me && me.role === "admin") { loadAdminOverview(); }
    }).catch(fail);
  });

  function renderUserRow(u, allowManage) {
    var li = el("li");
    li.appendChild(el("span", u.online ? "dot on" : "dot"));
    var main = el("span", "grow", u.display_name);
    main.appendChild(el("span", "sub", "@" + u.handle + (u.status !== "active" ? " · disabled" : "")));
    li.appendChild(main);
    li.appendChild(el("span", "pill", u.handle === "admin" ? "super admin" : u.role));
    if (allowManage && me.role === "admin" && u.uid !== me.uid) {
      var toggle = el("button", "btn small", managing === u.uid ? "Close" : "Manage");
      toggle.type = "button";
      toggle.setAttribute("aria-label", (managing === u.uid ? "Close " : "Manage ") + "@" + u.handle);
      toggle.setAttribute("aria-expanded", String(managing === u.uid));
      toggle.addEventListener("click", function () {
        managing = managing === u.uid ? "" : u.uid;
        loadUsers();
      });
      li.appendChild(toggle);
    }
    return li;
  }

  function loadUsers(fromTimer) {
    api("GET", "/v2/users").then(function (users) {
      if (!me) { return; }
      if (fromTimer === true && managing) { return; }
      var list = $("users");
      var memberList = $("member-users");
      clear(list);
      clear(memberList);
      var online = 0;
      (users || []).forEach(function (u) {
        if (u.online) { online++; }
        if (list) {
          list.appendChild(renderUserRow(u, true));
          if (me.role === "admin" && managing === u.uid && u.uid !== me.uid) { list.appendChild(manageRow(u)); }
        }
        if (memberList) {
          memberList.appendChild(renderUserRow(u, false));
        }
        if (u.uid === me.uid) {
          var needCurrent = !!u.has_password && !(me.handle === "admin" && initialAdminPwActive);
          $("current-password-row").hidden = !needCurrent;
          $("current-password").required = needCurrent;
        }
      });
      if (!users || !users.length) {
        emptyRow(list, "Nobody has joined yet.");
        emptyRow(memberList, "Nobody has joined yet.");
      }
      $("f-online").textContent = online + " of " + (users ? users.length : 0);
    }).catch(fail);
  }

  function fact(dl, label, value) {
    var row = el("div");
    row.appendChild(el("dt", "", label));
    row.appendChild(el("dd", "", value));
    dl.appendChild(row);
  }

  function loadWorkspace() {
    api("GET", "/v1/status").then(function (st) {
      var dl = $("status");
      clear(dl);
      fact(dl, "Model", st.model + " (thinking " + st.thinking + ")");
      fact(dl, "Model key", st.has_key ? "configured" : "not configured");
      fact(dl, "Active session", st.active_session_id || "main");
      fact(dl, "Agent", st.running ? "working" : "idle");
    }).catch(fail);
    loadTodos();
    api("GET", "/v1/sessions").then(function (res) {
      var list = $("sessions");
      clear(list);
      (res.sessions || []).forEach(function (s) {
        var li = el("li");
        var main = el("span", "grow", s.title || s.id);
        main.appendChild(el("span", "sub", s.kind + " · " + (s.msg_count || 0) + " messages"));
        li.appendChild(main);
        if (s.id === res.active_id) { li.appendChild(el("span", "pill on", "active")); }
        list.appendChild(li);
      });
      if (!res.sessions || !res.sessions.length) { emptyRow(list, "No sessions yet."); }
    }).catch(fail);
  }

  function loadTodos() {
    api("GET", "/v1/apps/todos?filter=all").then(function (todos) {
      var list = $("todos");
      clear(list);
      (todos || []).forEach(function (t) {
        var li = el("li");
        var box = el("input");
        box.type = "checkbox";
        box.checked = !!t.done;
        box.setAttribute("aria-label", "Done: " + t.title);
        box.addEventListener("change", function () {
          api("POST", "/v1/apps/todos/" + encodeURIComponent(t.id) + "/toggle", { done: box.checked }).then(loadTodos).catch(fail);
        });
        li.appendChild(box);
        li.appendChild(el("span", t.done ? "grow done" : "grow", t.title));
        var rm = el("button", "btn small ghost", "Remove");
        rm.type = "button";
        rm.addEventListener("click", function () {
          api("DELETE", "/v1/apps/todos/" + encodeURIComponent(t.id)).then(loadTodos).catch(fail);
        });
        li.appendChild(rm);
        list.appendChild(li);
      });
      if (!todos || !todos.length) { emptyRow(list, "Nothing to do."); }
    }).catch(fail);
  }

  $("todo-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var title = $("todo-title").value.trim();
    if (!title) { return; }
    api("POST", "/v1/apps/todos", { title: title }).then(function () {
      $("todo-title").value = "";
      loadTodos();
    }).catch(fail);
  });

  // ---------- Cloud Projects (Mobile Claude Project Cockpit) ----------

  var activeCloudProject = null;
  var latestThreadsCache = [];

  function loadCloudProjects() {
    api("GET", "/v2/projects").then(function (res) {
      var list = $("cloud-projects");
      if (!list) { return; }
      clear(list);
      var projects = (res && res.projects) ? res.projects : (Array.isArray(res) ? res : []);
      projects.forEach(function (p) {
        var li = el("li");
        var main = el("span", "grow", p.title || p.id);
        var pThreads = latestThreadsCache.filter(function (t) { return t.anchor_project === p.id; });
        var workingCnt = pThreads.filter(function (t) { return !!t.running; }).length;
        main.appendChild(el("span", "sub", (p.kind || "project") + " · " + pThreads.length + " threads" + (workingCnt ? " (" + workingCnt + " working)" : "")));
        li.appendChild(main);
        var btn = el("button", "btn small", activeCloudProject && activeCloudProject.id === p.id ? "Selected" : "Cockpit");
        btn.type = "button";
        btn.addEventListener("click", function () {
          activeCloudProject = p;
          renderProjectCockpit();
          loadCloudProjects();
        });
        li.appendChild(btn);
        list.appendChild(li);
      });
      if (!projects.length) {
        emptyRow(list, "No cloud projects joined under this account yet.");
      }
      if (activeCloudProject) { renderProjectCockpit(); }
    }).catch(function () { /* server without shared projects keeps working */ });
  }

  function renderProjectCockpit() {
    var box = $("project-cockpit");
    if (!box) { return; }
    if (!activeCloudProject) { box.hidden = true; return; }
    box.hidden = false;
    $("project-cockpit-title").textContent = (activeCloudProject.title || activeCloudProject.id) + " · Threads";
    var ul = $("project-threads");
    clear(ul);
    var pThreads = latestThreadsCache.filter(function (t) { return t.anchor_project === activeCloudProject.id; });
    pThreads.forEach(function (t) {
      var li = el("li");
      var badge = t.sync_mode === "device" ? "[Mac] " : "[Cloud] ";
      var main = el("span", "grow", badge + (t.title || t.id));
      main.appendChild(el("span", "sub", (t.running ? "Working" : "Idle / Ready") + " · " + fmtTime(t.updated_at)));
      li.appendChild(main);
      if (t.running) { li.appendChild(el("span", "pill on", "working")); }
      var openBtn = el("button", "btn small", "Open");
      openBtn.type = "button";
      openBtn.addEventListener("click", function () { openThread(t.id, t.title); });
      li.appendChild(openBtn);
      ul.appendChild(li);
    });
    if (!pThreads.length) {
      emptyRow(ul, "No threads in this project yet. Tap Main Chat or + Task thread.");
    }
  }

  if ($("project-coord-btn")) {
    $("project-coord-btn").addEventListener("click", function () {
      if (!activeCloudProject) { return; }
      var coordTitle = (activeCloudProject.title || activeCloudProject.id) + " · Coordinator";
      var existing = latestThreadsCache.find(function (t) {
        return t.anchor_project === activeCloudProject.id && (t.title || "").indexOf("Coordinator") !== -1;
      });
      if (existing) {
        openThread(existing.id, existing.title);
        return;
      }
      api("POST", "/v2/threads", {
        kind: "workbench",
        title: coordTitle,
        sync_mode: "server",
        anchor_project: activeCloudProject.id
      }).then(function (t) {
        loadThreads();
        openThread(t.id, t.title);
      }).catch(fail);
    });
  }

  if ($("project-new-thread-btn")) {
    $("project-new-thread-btn").addEventListener("click", function () {
      if (!activeCloudProject) { return; }
      var title = window.prompt("Task thread title:", "New task");
      if (!title || !title.trim()) { return; }
      api("POST", "/v2/threads", {
        kind: "workbench",
        title: title.trim(),
        sync_mode: "server",
        anchor_project: activeCloudProject.id
      }).then(function (t) {
        loadThreads();
        openThread(t.id, t.title);
      }).catch(fail);
    });
  }

  // ---------- Synced threads ----------

  function loadThreads() {
    api("GET", "/v2/threads").then(function (res) {
      var list = $("threads");
      clear(list);
      var threads = res.threads || [];
      latestThreadsCache = threads;
      if (activeCloudProject) { renderProjectCockpit(); }
      threads.forEach(function (t) {
        var li = el("li");
        var main = el("span", "grow", t.title || t.id);
        var where = t.sync_mode === "device"
          ? "tools on " + (t.device_name || "a device") + (t.device_online ? " (online)" : " (offline)")
          : "server only";
        main.appendChild(el("span", "sub", t.kind + " · " + where + " · " + fmtTime(t.updated_at)));
        li.appendChild(main);
        if (t.running) { li.appendChild(el("span", "pill on", "working")); }
        var show = el("button", "btn small", "Open");
        show.type = "button";
        show.setAttribute("aria-label", "Open " + (t.title || t.id));
        show.addEventListener("click", function () { openThread(t.id, t.title); });
        li.appendChild(show);
        var rm = el("button", "btn small danger", "Delete");
        rm.type = "button";
        rm.setAttribute("aria-label", "Delete " + (t.title || t.id));
        rm.addEventListener("click", function () {
          if (!window.confirm("Delete \"" + (t.title || t.id) + "\" on every device?")) { return; }
          api("DELETE", "/v2/threads/" + encodeURIComponent(t.id)).then(function () {
            if (open && open.id === t.id) { closeThread(); }
            loadThreads();
            if (me && me.role === "admin") { loadAdminOverview(); }
          }).catch(fail);
        });
        li.appendChild(rm);
        list.appendChild(li);
      });
      if (!threads.length) { emptyRow(list, "No synced threads."); }
    }).catch(fail);
  }

  function closeThread() {
    if (open && open.timer) { clearTimeout(open.timer); }
    open = null;
    $("thread-view").hidden = true;
    clear($("thread-log"));
  }

  function openThread(id, title) {
    closeThread();
    open = { id: id, seq: 0, timer: null, node: null, busy: false };
    $("thread-name").textContent = title || id;
    $("thread-view").hidden = false;
    pollThread(open);
  }

  function bubble(cls, text) {
    var n = el("div", "msg " + cls, text);
    $("thread-log").appendChild(n);
    return n;
  }

  function showEvent(cur, ev) {
    switch (ev.kind) {
      case "user_input":
        cur.node = null;
        bubble("user", ev.text);
        break;
      case "text_delta":
        if (!cur.node) { cur.node = bubble("agent", ""); }
        cur.node.textContent += ev.text || "";
        break;
      case "tool_start":
        cur.node = null;
        bubble("tool", ev.tool);
        break;
      case "tool_end":
        if (ev.is_error) { bubble("tool", (ev.tool || "tool") + " failed"); }
        break;
      case "error":
        cur.node = null;
        bubble("tool error", ev.text);
        break;
      case "turn_done":
        cur.node = null;
        break;
    }
  }

  function pollThread(cur) {
    if (open !== cur) { return; }
    clearTimeout(cur.timer);
    var path = "/v2/threads/" + encodeURIComponent(cur.id) + "/events?limit=500&since=" + cur.seq;
    api("GET", path).then(function (res) {
      if (open !== cur) { return; }
      var log = $("thread-log");
      var atEnd = log.scrollHeight - log.scrollTop - log.clientHeight < 40;
      (res.events || []).forEach(function (env) {
        if (env.seq <= cur.seq) { return; }
        cur.seq = env.seq;
        showEvent(cur, env.event);
      });
      if (atEnd) { log.scrollTop = log.scrollHeight; }
      cur.busy = !!res.running;
      $("thread-stop").disabled = !cur.busy;
      var more = res.events && res.events.length && cur.seq < res.last_seq;
      cur.timer = setTimeout(function () { pollThread(cur); }, more ? 0 : cur.busy ? 700 : 5000);
    }).catch(function (err) {
      if (open !== cur) { return; }
      if (err.status === 404) { closeThread(); loadThreads(); return; }
      if (err.status === 401) { fail(err); return; }
      cur.timer = setTimeout(function () { pollThread(cur); }, 5000);
    });
  }

  $("thread-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    api("POST", "/v2/threads", { kind: "side", title: $("thread-title").value.trim(), sync_mode: "server" }).then(function (t) {
      $("thread-title").value = "";
      loadThreads();
      openThread(t.id, t.title);
      if (me && me.role === "admin") { loadAdminOverview(); }
    }).catch(fail);
  });

  $("thread-input").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var cur = open;
    var text = $("thread-text").value.trim();
    if (!cur || !text) { return; }
    var bytes = new Uint8Array(12);
    crypto.getRandomValues(bytes);
    var key = Array.prototype.map.call(bytes, function (b) { return ("0" + b.toString(16)).slice(-2); }).join("");
    var button = $("thread-input").querySelector("button[type=submit]");
    button.disabled = true;
    api("POST", "/v2/threads/" + encodeURIComponent(cur.id) + "/input", { key: key, text: text }).then(function () {
      $("thread-text").value = "";
      pollThread(cur);
    }).catch(fail).then(function () { button.disabled = false; });
  });

  $("thread-stop").addEventListener("click", function () {
    if (open) { api("POST", "/v2/threads/" + encodeURIComponent(open.id) + "/abort", {}).catch(fail); }
  });

  function loadDevices() {
    var path = me.role === "admin" ? "/v2/devices?all=1" : "/v2/devices";
    api("GET", path).then(function (devices) {
      var list = $("devices");
      clear(list);
      (devices || []).forEach(function (d) {
        var li = el("li");
        var main = el("span", "grow", d.name + (me.role === "admin" ? "  ·  @" + d.handle : ""));
        main.appendChild(el("span", "sub", d.platform + " · last seen " + fmtTime(d.last_seen_at) + " · " + d.device_id));
        li.appendChild(main);
        if (d.current) { li.appendChild(el("span", "pill on", "this browser")); }
        if (d.revoked) {
          li.appendChild(el("span", "pill", "revoked"));
        } else {
          var rv = el("button", "btn small danger", "Revoke");
          rv.type = "button";
          rv.addEventListener("click", function () {
            var what = d.current ? "this browser (you will be signed out)" : d.name;
            if (!window.confirm("Revoke " + what + "?")) { return; }
            api("DELETE", "/v2/auth/devices/" + encodeURIComponent(d.device_id)).then(function () {
              if (d.current) { signOut(""); } else { loadDevices(); if (me && me.role === "admin") { loadAdminOverview(); } }
            }).catch(fail);
          });
          li.appendChild(rv);
        }
        list.appendChild(li);
      });
      if (!devices || !devices.length) { emptyRow(list, "No devices."); }
    }).catch(fail);
  }

  function showCode(box, invite, withCommand) {
    clear(box);
    box.appendChild(el("div", "code", invite.code));
    box.appendChild(el("div", "muted small", "Shown once. Valid until " + fmtTime(invite.expires_at) + "."));
    var actions = el("div", "actions");
    actions.appendChild(copyButton(invite.code, "Copy code"));
    if (withCommand && invite.join_command) {
      box.appendChild(el("div", "cmd", invite.join_command));
      actions.appendChild(copyButton(invite.join_command, "Copy command"));
    }
    box.appendChild(actions);
    box.hidden = false;
  }

  $("device-invite").addEventListener("click", function () {
    api("POST", "/v2/auth/device-invites", {}).then(function (inv) {
      showCode($("device-invite-out"), inv, true);
    }).catch(fail);
  });

  $("invite-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    api("POST", "/v2/auth/invites", { role: $("invite-role").value, ttl: $("invite-ttl").value }).then(function (inv) {
      showCode($("invite-out"), inv, true);
      loadInvites();
      loadAdminOverview();
    }).catch(fail);
  });

  function loadInvites() {
    api("GET", "/v2/auth/invites").then(function (invites) {
      var list = $("invites");
      clear(list);
      var now = Date.now();
      var open = (invites || []).filter(function (i) {
        return i.uses < i.max_uses && new Date(i.expires_at).getTime() > now;
      });
      open.forEach(function (i) {
        var li = el("li");
        var main = el("span", "grow", i.kind + " invite · " + i.role);
        main.appendChild(el("span", "sub", "expires " + fmtTime(i.expires_at) + " · used " + i.uses + " of " + i.max_uses));
        li.appendChild(main);
        var rm = el("button", "btn small danger", "Withdraw");
        rm.type = "button";
        rm.addEventListener("click", function () {
          api("DELETE", "/v2/auth/invites/" + encodeURIComponent(i.id)).then(function () {
            loadInvites();
            loadAdminOverview();
          }).catch(fail);
        });
        li.appendChild(rm);
        list.appendChild(li);
      });
      if (!open.length) { emptyRow(list, "No open invites."); }
    }).catch(fail);
  }

  // ---------- Start ----------

  loadInfo().catch(function () { /* sign-in form still works */ }).then(function () {
    if (token()) { enter(); } else { showSignIn(); }
  });
})();
