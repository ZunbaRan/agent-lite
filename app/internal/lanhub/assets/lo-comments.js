// Agent Lite unified comment rail.
//
// One component for GenOffice (Word / PDF / Slides / Sheets) and every Studio editor:
//   - root comment + once-indented replies joined by a thread guide
//   - three independent folds: thread, reply list, single long message
//   - per-message reply targeting ("回复 @name：") with an inline composer
//   - keyed thread patching, so drafts / focus / scroll survive live updates
//   - one Markdown renderer, one @mention popup, one identity (name + avatar) helper
//
// Hosts feed it normalized threads through setThreads() and supply the actions
// (create / reply / resolve / remove / approve / jump). `fromOffice`, `fromStudio`
// and `mountStudio` adapt the two existing wire formats; wire protocols are unchanged.
(function () {
  'use strict';
  if (window.LoComments && window.LoComments.__v === 1) return;

  // ---------------------------------------------------------------- utils
  function esc(s) {
    return String(s == null ? '' : s)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  }
  function reEsc(s) { return String(s).replace(/[.*+?^${}()|[\]\\]/g, '\\$&'); }
  function storeGet(store, key) { try { return store.getItem(key) || ''; } catch (_) { return ''; } }
  function storeSet(store, key, val) { try { store.setItem(key, val); } catch (_) {} }
  function jsonGet(store, key) {
    try { var v = JSON.parse(store.getItem(key) || 'null'); return v && typeof v === 'object' ? v : {}; } catch (_) { return {}; }
  }
  function local() { try { return window.localStorage; } catch (_) { return null; } }
  function session() { try { return window.sessionStorage; } catch (_) { return null; } }
  function pad2(n) { return (n < 10 ? '0' : '') + n; }

  function relTime(ts) {
    if (!ts) return '';
    var now = Date.now();
    var sec = Math.max(0, Math.floor((now - ts) / 1000));
    if (sec < 30) return '刚刚';
    if (sec < 3600) return Math.max(1, Math.floor(sec / 60)) + ' 分钟前';
    var d = new Date(ts), n = new Date(now);
    var hm = pad2(d.getHours()) + ':' + pad2(d.getMinutes());
    var dayStart = new Date(n.getFullYear(), n.getMonth(), n.getDate()).getTime();
    if (ts >= dayStart) return Math.floor(sec / 3600) + ' 小时前';
    if (ts >= dayStart - 86400000) return '昨天 ' + hm;
    var md = (d.getMonth() + 1) + '月' + d.getDate() + '日';
    return d.getFullYear() === n.getFullYear() ? md : d.getFullYear() + '年' + md;
  }
  function fullTime(ts) {
    if (!ts) return '';
    var d = new Date(ts);
    return d.getFullYear() + '-' + pad2(d.getMonth() + 1) + '-' + pad2(d.getDate()) + ' ' + pad2(d.getHours()) + ':' + pad2(d.getMinutes());
  }

  function svg(path, size) {
    var s = size || 14;
    return '<svg width="' + s + '" height="' + s + '" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' + path + '</svg>';
  }
  var ICON = {
    comment: '<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/>',
    reply: '<polyline points="9 14 4 9 9 4"/><path d="M20 20v-7a4 4 0 0 0-4-4H4"/>',
    check: '<polyline points="20 6 9 17 4 12"/>',
    reopen: '<path d="M3 12a9 9 0 1 0 3-6.7"/><polyline points="3 4 3 9 8 9"/>',
    more: '<circle cx="5" cy="12" r="1.3" fill="currentColor"/><circle cx="12" cy="12" r="1.3" fill="currentColor"/><circle cx="19" cy="12" r="1.3" fill="currentColor"/>',
    chevron: '<polyline points="6 9 12 15 18 9"/>',
    close: '<line x1="18" y1="6" x2="6" y2="18"/><line x1="6" y1="6" x2="18" y2="18"/>',
    foldAll: '<polyline points="7 4 12 9 17 4"/><polyline points="7 20 12 15 17 20"/>',
    unfoldAll: '<polyline points="7 9 12 4 17 9"/><polyline points="7 15 12 20 17 15"/>',
    trash: '<polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/><path d="M10 11v6M14 11v6M9 6V4h6v2"/>',
    copy: '<rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/>'
  };

  function copyText(text) {
    var done = function () {
      var ta = document.createElement('textarea');
      ta.value = text; ta.style.cssText = 'position:fixed;opacity:0;';
      document.body.appendChild(ta); ta.select();
      try { document.execCommand('copy'); } catch (_) {}
      ta.remove();
    };
    if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(text).catch(done);
    else done();
  }

  function placePopup(pop, rect, alignRight) {
    var w = pop.offsetWidth, h = pop.offsetHeight;
    var vw = window.innerWidth, vh = window.innerHeight;
    var left = alignRight ? rect.right - w : rect.left;
    left = Math.max(8, Math.min(vw - w - 8, left));
    var top = rect.bottom + 6;
    if (top + h > vh - 8) top = rect.top - h - 6 >= 8 ? rect.top - h - 6 : Math.max(8, vh - h - 8);
    pop.style.left = Math.round(left) + 'px';
    pop.style.top = Math.round(top) + 'px';
  }

  // ---------------------------------------------------------------- identity
  // One display name for both product families. An explicit name lives in
  // `lanoffice_author` (also read by the Studio viewer shim); the zero-friction
  // automatic fallback ("局域网成员-XXX") is kept apart so it never overrides a
  // server-assigned Studio identity.
  var AUTHOR_KEY = 'agentlite_author';
  var AUTO_KEY = 'agentlite_author_auto';
  var LEGACY_KEY = 'lanoffice_author';
  var AUTO_RE = /^(本机作者|局域网成员)-[A-Z0-9]{2,4}$/;
  var PALETTE = ['#0F766E', '#1D4ED8', '#B45309', '#7C3AED', '#BE123C', '#0369A1', '#4338CA'];
  var legacyMigrated = false;

  function migrateLegacyName() {
    if (legacyMigrated) return;
    legacyMigrated = true;
    var ls = local();
    if (!ls) return;
    var legacy = storeGet(ls, LEGACY_KEY).trim();
    if (!legacy) return;
    if (AUTO_RE.test(legacy)) {
      if (!storeGet(ls, AUTO_KEY)) storeSet(ls, AUTO_KEY, legacy);
    } else if (!storeGet(ls, AUTHOR_KEY)) {
      storeSet(ls, AUTHOR_KEY, legacy);
    }
  }
  var identity = {
    saved: function () {
      migrateLegacyName();
      var ls = local(), ss = session();
      return ((ls && storeGet(ls, AUTHOR_KEY)) || (ss && storeGet(ss, AUTHOR_KEY)) || '').trim();
    },
    name: function () {
      var saved = identity.saved();
      if (saved) return saved;
      var ls = local();
      var auto = ls ? storeGet(ls, AUTO_KEY) : '';
      if (!auto) {
        var host = location.hostname;
        var tag = host === '127.0.0.1' || host === 'localhost' ? '本机作者' : '局域网成员';
        auto = tag + '-' + Math.random().toString(36).slice(2, 5).toUpperCase();
        if (ls) storeSet(ls, AUTO_KEY, auto);
      }
      return auto;
    },
    set: function (name) {
      var clean = String(name || '').trim().slice(0, 40);
      if (!clean) return '';
      var ls = local(), ss = session();
      if (ls) storeSet(ls, AUTHOR_KEY, clean);
      if (ss) storeSet(ss, AUTHOR_KEY, clean);
      return clean;
    },
    initials: function (name, isAgent) {
      if (isAgent) return '✦';
      var n = String(name || '').trim();
      if (!n || n === '本机主办' || n === 'Owner' || n === '创建者') return '主';
      n = n.replace(/^(局域网成员|本机作者)-/, '');
      return (Array.from(n)[0] || '客').toUpperCase();
    },
    color: function (name) {
      var n = String(name || ''), h = 0;
      for (var i = 0; i < n.length; i++) h = (h * 31 + n.charCodeAt(i)) >>> 0;
      return PALETTE[h % PALETTE.length];
    },
    avatarHtml: function (name, isAgent) {
      return isAgent
        ? '<span class="lo-cmt-avatar is-agent" aria-hidden="true">✦</span>'
        : '<span class="lo-cmt-avatar" aria-hidden="true" style="background:' + identity.color(name) + '">' + esc(identity.initials(name, false)) + '</span>';
    },
    // Paints `btn` as the viewer's avatar.
    paintButton: function (btn, name) {
      btn.classList.add('lo-avatar-btn');
      btn.textContent = identity.initials(name, false);
      btn.style.background = identity.color(name);
      btn.title = '当前署名：' + name + '（点击修改）';
      btn.setAttribute('aria-label', btn.title);
      btn.dataset.fullName = name;
    },
    // Inline, non-reloading rename popover. `onSave(name)` may return a promise
    // resolving to the final (server-normalized) name.
    openPopover: function (anchorEl, cfg) {
      var wasOpenHere = identityPop && identityPop.anchor === anchorEl;
      closeIdentityPop();
      if (wasOpenHere) return;
      var pop = document.createElement('div');
      pop.className = 'lo-cmt-pop is-identity';
      pop.innerHTML = '<h4>修改协作署名</h4><p></p><form><input type="text" maxlength="40" placeholder="输入你的名字" aria-label="协作署名" /><button type="submit" class="lo-cmt-btn is-primary">保存</button></form>';
      document.body.appendChild(pop);
      pop.querySelector('p').textContent = (cfg.note || '评论与协作光标会显示这个名字') + ' · 当前：' + cfg.name;
      var inp = pop.querySelector('input'), btn = pop.querySelector('button');
      inp.value = cfg.name;
      placePopup(pop, anchorEl.getBoundingClientRect(), true);
      inp.focus(); inp.select();
      pop.querySelector('form').addEventListener('submit', function (e) {
        e.preventDefault();
        var next = inp.value.trim();
        if (!next) return;
        btn.disabled = true;
        Promise.resolve().then(function () { return cfg.onSave ? cfg.onSave(next) : next; }).then(function (finalName) {
          identity.set(finalName || next);
          closeIdentityPop();
        }).catch(function () { btn.disabled = false; inp.focus(); });
      });
      pop.addEventListener('keydown', function (e) { if (e.key === 'Escape') { e.preventDefault(); closeIdentityPop(); anchorEl.focus(); } });
      identityPop = { el: pop, anchor: anchorEl };
    }
  };
  var identityPop = null;
  function closeIdentityPop() { if (identityPop) { identityPop.el.remove(); identityPop = null; } }
  document.addEventListener('mousedown', function (e) {
    if (identityPop && !identityPop.el.contains(e.target) && !identityPop.anchor.contains(e.target)) closeIdentityPop();
  }, true);

  // ---------------------------------------------------------------- markdown
  var AGENT_ALIASES = ['agent', 'agent lite', 'ai', '助手'];
  var mentionReCache = { key: '', re: null };

  function mentionRegex(names) {
    var key = names.join('\u0000');
    if (mentionReCache.key === key) return mentionReCache.re;
    var alts = names.map(function (n) { return reEsc(esc(n)); }).filter(Boolean).sort(function (a, b) { return b.length - a.length; });
    mentionReCache = { key: key, re: alts.length ? new RegExp('(^|[\\s，,。：:;；(（\\[【>])@(' + alts.join('|') + ')(?![A-Za-z0-9_])', 'gi') : null };
    return mentionReCache.re;
  }
  function slot(ctx, html) { ctx.slots.push(html); return '\u0001' + (ctx.slots.length - 1) + '\u0002'; }
  function unslot(ctx, s) {
    for (var guard = 0; guard < 4 && s.indexOf('\u0001') >= 0; guard++) {
      s = s.replace(/\u0001(\d+)\u0002/g, function (_, i) { return ctx.slots[+i]; });
    }
    return s;
  }
  function linkHtml(url, labelHtml) {
    return '<a href="' + esc(url) + '" target="_blank" rel="noopener noreferrer">' + labelHtml + '</a>';
  }
  function inlineMd(raw, ctx, full) {
    var s = String(raw);
    s = s.replace(/`([^`\n]+)`/g, function (_, c) { return slot(ctx, '<code>' + esc(c) + '</code>'); });
    if (full) {
      s = s.replace(/\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/g, function (_, t, u) { return slot(ctx, linkHtml(u, esc(t))); });
    }
    s = s.replace(/https?:\/\/[^\s<>"'`\u0001\u0002]+/g, function (u) {
      var trail = '';
      var m = u.match(/[.,;:!?)\]}，。；：！？）】]+$/);
      if (m) { trail = m[0]; u = u.slice(0, -trail.length); }
      return u.length > 8 ? slot(ctx, linkHtml(u, esc(u))) + trail : u + trail;
    });
    s = esc(s);
    if (full) {
      s = s.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
      s = s.replace(/(^|[^\w*])\*([^\s*][^*\n]*?)\*(?![\w*])/g, '$1<em>$2</em>');
      s = s.replace(/~~([^~\n]+)~~/g, '<del>$1</del>');
    }
    var re = mentionRegex(ctx.names);
    if (re) {
      re.lastIndex = 0;
      s = s.replace(re, function (_, pre, name) {
        var isAgent = ctx.agentSet[name.toLowerCase()] === true;
        return pre + '<span class="lo-mention' + (isAgent ? ' is-agent' : '') + '">@' + name + '</span>';
      });
    }
    return s;
  }

  var LIST_RE = /^(\s*)([-*•]|\d+[.)])\s+(.*)$/;
  var TABLE_ROW_RE = /^\s*\|.*\|\s*$/;
  function isBlockStart(line) {
    return TABLE_ROW_RE.test(line) || /^#{1,6}\s+/.test(line) || /^\s*>\s?/.test(line) || LIST_RE.test(line) || /^\u0003\d+\u0003$/.test(line.trim());
  }
  function parseList(lines, i, baseIndent, ctx) {
    var ordered = /\d/.test(lines[i].match(LIST_RE)[2]);
    var items = [];
    while (i < lines.length) {
      var m = lines[i].match(LIST_RE);
      if (!m) break;
      var indent = m[1].replace(/\t/g, '  ').length;
      if (indent < baseIndent) break;
      if (indent >= baseIndent + 2 && items.length) {
        var sub = parseList(lines, i, indent, ctx);
        items[items.length - 1].sub += sub.html;
        i = sub.next;
        continue;
      }
      if (items.length && /\d/.test(m[2]) !== ordered) break;
      items.push({ text: m[3], sub: '' });
      i++;
    }
    var html = items.map(function (it) {
      var task = it.text.match(/^\[( |x|X)\]\s+(.*)$/);
      if (task) {
        return '<li class="is-task"><input type="checkbox" disabled' + (task[1] === ' ' ? '' : ' checked') + ' />' + inlineMd(task[2], ctx, true) + it.sub + '</li>';
      }
      return '<li>' + inlineMd(it.text, ctx, true) + it.sub + '</li>';
    }).join('');
    return { html: (ordered ? '<ol>' : '<ul>') + html + (ordered ? '</ol>' : '</ul>'), next: i };
  }
  function parseTable(lines, i, ctx) {
    var rows = [], j = i;
    while (j < lines.length && TABLE_ROW_RE.test(lines[j])) {
      rows.push(lines[j].trim().replace(/^\||\|$/g, '').split('|').map(function (c) { return c.trim(); }));
      j++;
    }
    if (rows.length < 2 || !rows[1].every(function (c) { return /^:?-{2,}:?$/.test(c); })) return null;
    var head = '<thead><tr>' + rows[0].map(function (c) { return '<th>' + inlineMd(c, ctx, true) + '</th>'; }).join('') + '</tr></thead>';
    var body = '<tbody>' + rows.slice(2).map(function (r) {
      return '<tr>' + r.map(function (c) { return '<td>' + inlineMd(c, ctx, true) + '</td>'; }).join('') + '</tr>';
    }).join('') + '</tbody>';
    return { html: '<div class="lo-md-table"><table>' + head + body + '</table></div>', next: j };
  }
  function renderBlocks(text, ctx) {
    var src = String(text || '').replace(/\r\n?/g, '\n');
    var fences = [];
    src = src.replace(/```[^\n]*\n([\s\S]*?)(?:```|$)/g, function (_, code) {
      fences.push(code.replace(/\n$/, ''));
      return '\n\u0003' + (fences.length - 1) + '\u0003\n';
    });
    // Agents sometimes emit a whole table on one line, or glue it to the sentence before it.
    src = src.replace(/\|\s*\|\s*(?=-{2,}|[^\n|]+\|)/g, '|\n|');
    src = src.replace(/([^\n|])\s*(\|[^\n]+\|\n\|[\s:\-|]+\|)/g, '$1\n$2');
    var lines = src.split('\n'), html = [], i = 0;
    while (i < lines.length) {
      var ln = lines[i];
      if (!ln.trim()) { i++; continue; }
      var fence = ln.trim().match(/^\u0003(\d+)\u0003$/);
      if (fence) {
        html.push('<div class="lo-md-pre"><button type="button" class="lo-md-copy" data-act="copy-code">复制</button><pre><code>' + esc(fences[+fence[1]]) + '</code></pre></div>');
        i++; continue;
      }
      if (TABLE_ROW_RE.test(ln)) {
        var tb = parseTable(lines, i, ctx);
        if (tb) { html.push(tb.html); i = tb.next; continue; }
      }
      var hm = ln.match(/^#{1,6}\s+(.+)$/);
      if (hm) { html.push('<p class="lo-md-h">' + inlineMd(hm[1], ctx, true) + '</p>'); i++; continue; }
      if (/^\s*>\s?/.test(ln)) {
        var bq = [];
        while (i < lines.length && /^\s*>\s?/.test(lines[i])) { bq.push(inlineMd(lines[i].replace(/^\s*>\s?/, ''), ctx, true)); i++; }
        html.push('<blockquote>' + bq.join('<br/>') + '</blockquote>');
        continue;
      }
      if (LIST_RE.test(ln)) {
        var list = parseList(lines, i, ln.match(LIST_RE)[1].replace(/\t/g, '  ').length, ctx);
        html.push(list.html); i = list.next; continue;
      }
      var para = [inlineMd(ln, ctx, true)];
      i++;
      while (i < lines.length && lines[i].trim() && !isBlockStart(lines[i])) { para.push(inlineMd(lines[i], ctx, true)); i++; }
      html.push('<p>' + para.join('<br/>') + '</p>');
    }
    return html.join('');
  }
  function renderLite(text, ctx) {
    var src = String(text || '').replace(/\r\n?/g, '\n').replace(/\n{3,}/g, '\n\n').trim();
    return src.split(/\n\n/).map(function (p) {
      return '<p>' + p.split('\n').map(function (l) { return inlineMd(l, ctx, false); }).join('<br/>') + '</p>';
    }).join('');
  }
  // renderMd(text, { lite, mentions: [names], agentNames: [names] })
  // `lite` (human messages) keeps mentions, links, inline code and line breaks only,
  // so ordinary prose such as "2*3*4" or "1. 先" is never reformatted.
  function renderMd(text, opts) {
    var o = opts || {};
    var agentNames = (o.agentNames || []).concat(AGENT_ALIASES);
    var agentSet = {};
    agentNames.forEach(function (n) { if (n) agentSet[String(n).toLowerCase()] = true; });
    var names = agentNames.concat(o.mentions || []).filter(function (n, idx, arr) { return n && arr.indexOf(n) === idx; });
    var ctx = { slots: [], names: names, agentSet: agentSet };
    return unslot(ctx, o.lite ? renderLite(text, ctx) : renderBlocks(text, ctx));
  }
  function plainText(text, max) {
    var s = String(text || '')
      .replace(/```[^\n]*\n?/g, ' ')
      .replace(/^\s*\|[\s:\-|]+\|\s*$/gm, ' ')
      .replace(/\[([^\]]+)\]\((https?:[^)]+)\)/g, '$1')
      .replace(/^\s*(#{1,6}|>|[-*•]|\d+[.)])\s+/gm, '')
      .replace(/[*`~|]+/g, ' ')
      .replace(/\s+/g, ' ').trim();
    return max && s.length > max ? s.slice(0, max) + '…' : s;
  }

  // ---------------------------------------------------------------- @mention popup
  // Works for every `.lo-cmt-input` and any host field marked `data-lo-mention`.
  var mentionCtx = { agentName: 'Agent', roster: function () { return []; } };
  var mention = { pop: null, open: false, el: null, start: -1, items: [], idx: 0 };

  function isMentionField(el) {
    return !!(el && el.matches && el.matches('textarea.lo-cmt-input, textarea[data-lo-mention], input[data-lo-mention]'));
  }
  function mentionCandidates(query) {
    var q = String(query || '').toLowerCase();
    var agent = mentionCtx.agentName || 'Agent';
    var list = [];
    var aliases = [agent.toLowerCase()].concat(AGENT_ALIASES);
    if (!q || aliases.some(function (a) { return a.indexOf(q) >= 0; })) list.push({ name: agent, agent: true, sub: 'AI 助手' });
    var seen = {};
    seen[agent.toLowerCase()] = true;
    (mentionCtx.roster() || []).forEach(function (p) {
      var name = String((p && p.name) || '').trim();
      if (!name || p.kind === 'agent' || /\s/.test(name) || seen[name.toLowerCase()]) return;
      seen[name.toLowerCase()] = true;
      if (!q || name.toLowerCase().indexOf(q) >= 0) list.push({ name: name, agent: false, sub: p.sub || '协作成员' });
    });
    return list.slice(0, 8);
  }
  function closeMention() {
    mention.open = false; mention.el = null;
    if (mention.pop) mention.pop.style.display = 'none';
  }
  function setFieldValue(el, value) {
    var proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    var desc = Object.getOwnPropertyDescriptor(proto, 'value');
    if (desc && desc.set) desc.set.call(el, value); else el.value = value;
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }
  function pickMention(i) {
    var it = mention.items[i], el = mention.el;
    if (!mention.open || !el || !it) return;
    var pos = typeof el.selectionStart === 'number' ? el.selectionStart : el.value.length;
    var ins = '@' + it.name + ' ';
    var caret = mention.start + ins.length;
    var next = el.value.slice(0, mention.start) + ins + el.value.slice(pos);
    closeMention();
    setFieldValue(el, next);
    el.focus();
    try { el.setSelectionRange(caret, caret); } catch (_) {}
  }
  function renderMention() {
    if (!mention.open || !mention.el || !mention.items.length) { closeMention(); return; }
    if (!mention.pop) {
      mention.pop = document.createElement('div');
      mention.pop.className = 'lo-cmt-pop';
      mention.pop.setAttribute('role', 'listbox');
      document.body.appendChild(mention.pop);
      mention.pop.addEventListener('mousedown', function (e) {
        e.preventDefault();
        var row = e.target.closest('[data-mi]');
        if (row) pickMention(+row.dataset.mi);
      });
    }
    mention.pop.innerHTML = mention.items.map(function (it, i) {
      return '<div class="lo-cmt-pop-item' + (i === mention.idx ? ' is-active' : '') + '" role="option" aria-selected="' + (i === mention.idx) + '" data-mi="' + i + '">' +
        identity.avatarHtml(it.name, it.agent) + '<span class="lo-cmt-pop-name">' + esc(it.name) + '</span><span class="lo-cmt-pop-sub">' + esc(it.sub) + '</span></div>';
    }).join('');
    mention.pop.style.display = 'block';
    var r = mention.el.getBoundingClientRect();
    var h = mention.pop.offsetHeight, w = mention.pop.offsetWidth;
    var top = r.top > h + 12 ? r.top - h - 6 : Math.min(window.innerHeight - h - 8, r.bottom + 6);
    mention.pop.style.top = Math.max(8, Math.round(top)) + 'px';
    mention.pop.style.left = Math.max(8, Math.min(window.innerWidth - w - 8, Math.round(r.left))) + 'px';
  }
  function checkMention(el) {
    var pos = typeof el.selectionStart === 'number' ? el.selectionStart : el.value.length;
    var head = el.value.slice(0, pos);
    var m = head.match(/(^|[\s，,。：:;；(（\[【])@([^\s@]{0,24})$/);
    if (!m) { closeMention(); return; }
    var items = mentionCandidates(m[2]);
    if (!items.length) { closeMention(); return; }
    mention.open = true; mention.el = el; mention.start = head.length - m[2].length - 1; mention.items = items; mention.idx = 0;
    renderMention();
  }
  document.addEventListener('input', function (e) { if (isMentionField(e.target)) checkMention(e.target); }, true);
  document.addEventListener('keydown', function (e) {
    if (!mention.open || e.target !== mention.el) return;
    var n = mention.items.length;
    if (e.key === 'ArrowDown') { e.preventDefault(); mention.idx = (mention.idx + 1) % n; renderMention(); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); mention.idx = (mention.idx - 1 + n) % n; renderMention(); }
    else if ((e.key === 'Enter' || e.key === 'Tab') && !e.isComposing && e.keyCode !== 229) { e.preventDefault(); e.stopImmediatePropagation(); pickMention(mention.idx); }
    else if (e.key === 'Escape') { e.preventDefault(); e.stopImmediatePropagation(); closeMention(); }
  }, true);
  document.addEventListener('mousedown', function (e) {
    if (mention.open && e.target !== mention.el && !(mention.pop && mention.pop.contains(e.target))) closeMention();
  }, true);
  document.addEventListener('focusout', function (e) { if (mention.open && e.target === mention.el) setTimeout(function () { if (document.activeElement !== mention.el) closeMention(); }, 0); }, true);

  function insertAgentMention(el, agentName) {
    if (!el) return;
    var tag = '@' + agentName;
    if (el.value.indexOf(tag) < 0) {
      var s = typeof el.selectionStart === 'number' ? el.selectionStart : el.value.length;
      var before = el.value.slice(0, s), after = el.value.slice(s);
      var ins = (before && !/\s$/.test(before) ? ' ' : '') + tag + ' ';
      setFieldValue(el, before + ins + after);
      var caret = before.length + ins.length;
      el.focus();
      try { el.setSelectionRange(caret, caret); } catch (_) {}
    } else {
      el.focus();
    }
  }

  // ---------------------------------------------------------------- lightbox
  function openLightbox(src) {
    var box = document.createElement('div');
    box.className = 'lo-cmt-lightbox';
    box.setAttribute('role', 'dialog');
    box.setAttribute('aria-label', '截图预览');
    box.tabIndex = -1;
    var img = document.createElement('img');
    img.src = src; img.alt = '评论截图';
    box.appendChild(img);
    var prev = document.activeElement;
    function close() {
      box.remove();
      document.removeEventListener('keydown', onKey, true);
      if (prev && prev.focus) { try { prev.focus({ preventScroll: true }); } catch (_) {} }
    }
    function onKey(e) { if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); close(); } }
    box.addEventListener('click', close);
    document.addEventListener('keydown', onKey, true);
    document.body.appendChild(box);
    box.focus();
  }

  // ---------------------------------------------------------------- rail preference
  function railPref(docKey) {
    var key = 'lo:rail:' + docKey;
    return {
      get: function () { var ls = local(); return !!ls && storeGet(ls, key) === '1'; },
      set: function (open) { var ls = local(); if (ls) storeSet(ls, key, open ? '1' : '0'); }
    };
  }

  // ---------------------------------------------------------------- mount
  var CLAMP_HUMAN = 160, CLAMP_AGENT = 240, CLAMP_SLACK = 40;
  var REPLY_PAGE = 10, AUTO_COLLAPSE_OVER = 12, KEEP_OPEN_RECENT = 5, UNDO_MS = 5000;
  var FILTERS = [['open', '未解决'], ['resolved', '已解决'], ['all', '全部']];

  function mount(host, options) {
    var o = Object.assign({
      title: '评论',
      showTitle: true,
      docKey: location.pathname,
      agentName: 'Agent',
      viewer: function () { return { name: identity.name(), isHost: false }; },
      canComment: function () { return true; },
      roster: function () { return []; },
      anchor: null,           // () => { label, clearable } | null — what a new comment will attach to
      onClearAnchor: null,
      onClose: null,
      onCount: null,
      emptyHint: '',
      extras: [],             // [{ id, title, icon(svg path), onClick }]
      capabilities: {},
      actions: {}
    }, options || {});
    var caps = Object.assign({ reply: true, reopen: true, remove: true, approve: false }, o.capabilities);
    var act = o.actions;

    var S = {
      threads: [], filter: 'open', loaded: false,
      replyBox: null,        // { threadId, target: { id, author, excerpt, isAgent } | null }
      pages: {},             // threadId -> reply pages shown while expanded
      busy: {},              // draft key -> true while sending
      fail: {},              // draft key -> error text
      pendingDelete: {},     // threadId -> timer id
      flash: null,           // { threadId, msgId }
      autoCollapsed: {},
      knownMsgs: null
    };
    var ls = local(), ss = session();
    var foldKey = 'lo:fold:v2:' + o.docKey, draftKey = 'lo:draft:' + o.docKey;
    var fold = ls ? jsonGet(ls, foldKey) : {};
    ['t', 'r', 'm', 'seen'].forEach(function (k) { if (!fold[k] || typeof fold[k] !== 'object') fold[k] = {}; });
    var drafts = ss ? jsonGet(ss, draftKey) : {};
    function saveFold() { if (ls) storeSet(ls, foldKey, JSON.stringify(fold)); }
    // Forget fold state of threads and messages that no longer exist.
    function pruneFold(threads) {
      var tids = {}, mids = {}, changed = false;
      threads.forEach(function (t) {
        tids[t.id] = true;
        mids[t.root.id] = true;
        t.replies.forEach(function (r) { mids[r.id] = true; });
      });
      [['t', tids], ['r', tids], ['seen', tids], ['m', mids]].forEach(function (pair) {
        Object.keys(fold[pair[0]]).forEach(function (id) {
          if (!pair[1][id]) { delete fold[pair[0]][id]; changed = true; }
        });
      });
      if (changed) saveFold();
    }
    function saveDrafts() { if (ss) storeSet(ss, draftKey, JSON.stringify(drafts)); }

    var root = document.createElement('section');
    root.className = 'lo-cmt';
    root.setAttribute('aria-label', o.title);
    var extrasHtml = (o.extras || []).map(function (x, i) {
      return '<button type="button" class="lo-cmt-ibtn" data-act="extra" data-i="' + i + '" title="' + esc(x.title) + '" aria-label="' + esc(x.title) + '">' + svg(x.icon, 15) + '</button>';
    }).join('');
    var closeHtml = o.onClose ? '<button type="button" class="lo-cmt-ibtn" data-act="close" title="关闭' + esc(o.title) + '栏" aria-label="关闭' + esc(o.title) + '栏">' + svg(ICON.close, 15) + '</button>' : '';
    root.innerHTML =
      (o.showTitle
        ? '<div class="lo-cmt-hdr"><div class="lo-cmt-title">' + svg(ICON.comment, 15) + '<span>' + esc(o.title) + '</span><span class="lo-cmt-count" hidden></span></div>' + extrasHtml + closeHtml + '</div>'
        : '') +
      '<div class="lo-cmt-bar"><div class="lo-cmt-seg" role="tablist" aria-label="筛选' + esc(o.title) + '">' +
      FILTERS.map(function (f) { return '<button type="button" role="tab" data-act="filter" data-filter="' + f[0] + '">' + f[1] + '</button>'; }).join('') +
      '</div><button type="button" class="lo-cmt-ibtn" data-act="fold-all"></button>' + (o.showTitle ? '' : extrasHtml + closeHtml) + '</div>' +
      '<div class="lo-cmt-list" role="list"></div>' +
      '<div class="lo-cmt-dockslot"></div>' +
      '<div class="lo-cmt-sr" aria-live="polite"></div>';
    host.appendChild(root);
    var listEl = root.querySelector('.lo-cmt-list');
    var dockSlot = root.querySelector('.lo-cmt-dockslot');
    var liveEl = root.querySelector('.lo-cmt-sr');
    var countEl = root.querySelector('.lo-cmt-count');
    var foldAllBtn = root.querySelector('[data-act="fold-all"]');
    var nodes = {};            // threadId -> <article>
    var toastEl = null, toastTimer = 0, menuEl = null;

    // ---- derived state
    // Host callbacks read editor state that may not be loaded yet; a throw here must
    // never take the rail (or the editor script that mounts it) down with it.
    function ask(fn, fallback) { try { var v = fn(); return v == null ? fallback : v; } catch (_) { return fallback; } }
    function viewer() { var v = ask(o.viewer, {}); return { name: v.name || '', isHost: !!v.isHost }; }
    function canComment() { return !!ask(o.canComment, false); }
    function roster() { return ask(o.roster, []); }
    function byId(id) { for (var i = 0; i < S.threads.length; i++) if (S.threads[i].id === id) return S.threads[i]; return null; }
    function alive() { return S.threads.filter(function (t) { return !(t.id in S.pendingDelete); }); }
    function lastAt(t) { return t.replies.length ? Math.max(t.root.at || 0, t.replies[t.replies.length - 1].at || 0) : (t.root.at || 0); }
    function visible() {
      return alive().filter(function (t) {
        return S.filter === 'all' || (S.filter === 'resolved' ? t.resolved : !t.resolved);
      }).sort(function (a, b) { return (b.root.at || 0) - (a.root.at || 0); });
    }
    function recomputeAutoCollapse() {
      S.autoCollapsed = {};
      var open = alive().filter(function (t) { return !t.resolved; });
      if (open.length <= AUTO_COLLAPSE_OVER) return;
      open.sort(function (a, b) { return lastAt(b) - lastAt(a); }).slice(KEEP_OPEN_RECENT).forEach(function (t) { S.autoCollapsed[t.id] = true; });
    }
    function isCollapsed(t) {
      var ov = fold.t[t.id];
      if (ov === 'c') return true;
      if (ov === 'o') return false;
      if (S.replyBox && S.replyBox.threadId === t.id) return false;
      return t.resolved || S.autoCollapsed[t.id] === true;
    }
    function repliesShown(t) {
      var n = t.replies.length;
      if (n < 3) return n;
      if (fold.r[t.id] !== 'o') return 1;
      return Math.min(n, 1 + REPLY_PAGE * (S.pages[t.id] || 1));
    }
    function newCount(t) {
      var seen = fold.seen[t.id];
      if (typeof seen !== 'number') { fold.seen[t.id] = t.replies.length; return 0; }
      return Math.max(0, t.replies.length - seen);
    }
    function canRemove(t) {
      if (!caps.remove || !act.remove) return false;
      var v = viewer();
      return v.isHost || (canComment() && t.root.author.kind !== 'agent' && !!v.name && t.root.author.name === v.name);
    }
    function mdOpts() {
      var names = [];
      S.threads.forEach(function (t) {
        [t.root].concat(t.replies).forEach(function (m) { if (m.author.kind !== 'agent' && m.author.name && !/\s/.test(m.author.name)) names.push(m.author.name); });
      });
      roster().forEach(function (p) { if (p && p.name && p.kind !== 'agent' && !/\s/.test(p.name)) names.push(p.name); });
      return { mentions: names, agentNames: [o.agentName] };
    }

    // ---- html builders
    function ibtn(action, title, icon, extra) {
      return '<button type="button" class="lo-cmt-ibtn' + (extra && extra.cls ? ' ' + extra.cls : '') + '" data-act="' + action + '"' +
        (extra && extra.attrs ? ' ' + extra.attrs : '') + ' title="' + esc(title) + '" aria-label="' + esc(title) + '">' + svg(icon) + '</button>';
    }
    function msgHtml(t, m, isRoot, md, collapsed, hasBranch) {
      var agent = m.author.kind === 'agent';
      var commentable = canComment() && !!act.reply && caps.reply;
      var acts = '';
      if (commentable && !t.resolved) acts += ibtn('reply', '回复 ' + m.author.name, ICON.reply, { cls: isRoot ? 'lo-cmt-hover-only' : '', attrs: 'data-mid="' + esc(m.id) + '"' });
      if (isRoot) {
        if (canComment() && act.setResolved) {
          if (!t.resolved) acts += ibtn('resolve', '标记为已解决', ICON.check, { cls: 'is-ok' });
          else if (caps.reopen) acts += ibtn('reopen', '重新打开', ICON.reopen);
        }
        acts += ibtn('menu', '更多操作', ICON.more, { cls: 'lo-cmt-hover-only', attrs: 'aria-haspopup="menu"' });
        acts += ibtn('thread-toggle', collapsed ? '展开评论' : '折叠评论', ICON.chevron, { cls: 'lo-cmt-chevron', attrs: 'aria-expanded="' + (!collapsed) + '"' });
      }
      var tags = (agent ? '<span class="lo-cmt-tag">AI</span>' : '') +
        (isRoot && t.resolved ? '<span class="lo-cmt-tag is-ok">已解决</span>' : '') +
        (m.tags || []).map(function (tag) {
          return tag.kind === 'doc_synced' ? '<span class="lo-cmt-tag is-ok">已同步正文' + (tag.version ? ' v' + esc(tag.version) : '') + '</span>' : '';
        }).join('');
      var body, more = '';
      if (isRoot && collapsed) {
        body = '<div class="lo-cmt-body">' + esc(plainText(m.body, 220)) + '</div>';
      } else {
        var expanded = fold.m[m.id] === 'o';
        var replyTo = m.replyTo && m.replyTo.author
          ? '<button type="button" class="lo-cmt-replyto" data-act="goto" data-mid="' + esc(m.replyTo.id || '') + '" title="' + esc(m.replyTo.excerpt || '定位到被回复的评论') + '">回复 <b>@' + esc(m.replyTo.author) + '</b>：</button>'
          : '';
        var html = renderMd(m.body, Object.assign({ lite: !agent }, md));
        if (replyTo) html = /^<p>/.test(html) ? html.replace(/^<p>/, '<p>' + replyTo) : '<p>' + replyTo + '</p>' + html;
        body = '<div class="lo-cmt-body lo-md"' + (expanded ? '' : ' data-clamp="' + (agent ? CLAMP_AGENT : CLAMP_HUMAN) + '"') + '>' + html + '</div>';
        more = '<button type="button" class="lo-cmt-link" data-act="msg-toggle" data-mid="' + esc(m.id) + '" aria-expanded="' + expanded + '"' + (expanded ? '' : ' hidden') + '>' + (expanded ? '收起' : '展开全文') + '</button>';
      }
      var shot = !isRoot && m.image && m.image.full
        ? '<button type="button" class="lo-cmt-shot" data-act="zoom" data-src="' + esc(m.image.full) + '" aria-label="放大查看截图"><img loading="lazy" alt="评论截图" src="' + esc(m.image.thumb || m.image.full) + '" /></button>'
        : '';
      return '<div class="lo-cmt-msg ' + (isRoot ? 'is-root' : 'is-reply lo-cmt-branch') + (agent ? ' is-agent' : '') + (hasBranch ? ' has-branch' : '') + '" data-mid="' + esc(m.id) + '">' +
        identity.avatarHtml(m.author.name, agent) +
        '<div class="lo-cmt-main"><div class="lo-cmt-head"><span class="lo-cmt-name">' + esc(m.author.name || '协作成员') + '</span>' + tags +
        '<time class="lo-cmt-time" data-ts="' + (m.at || 0) + '" title="' + esc(fullTime(m.at)) + '"></time>' +
        (acts ? '<span class="lo-cmt-acts' + (isRoot ? ' is-pinned' : '') + '">' + acts + '</span>' : '') + '</div>' + body + more + shot + '</div></div>';
    }
    function aiHtml(t) {
      var ai = t.ai;
      if (!ai || !ai.status) return '';
      var name = esc(o.agentName);
      if (ai.status === 'running') {
        return '<div class="lo-cmt-ai is-running"><b>✦ ' + name + '</b> 处理中…<div class="lo-cmt-ai-step">' + esc(ai.step || '正在连接…') + '</div></div>';
      }
      if (ai.status === 'pending_approval') {
        var canApprove = caps.approve && act.approve && viewer().isHost && ai.runId;
        return '<div class="lo-cmt-ai"><b>✦ ' + name + '</b> 等待主办人放行' +
          (canApprove
            ? '<div class="lo-cmt-ai-row"><button type="button" class="lo-cmt-btn is-primary" data-act="approve" data-run="' + esc(ai.runId) + '">批准执行</button><button type="button" class="lo-cmt-btn" data-act="reject" data-run="' + esc(ai.runId) + '">拒绝</button></div>'
            : '') + '</div>';
      }
      if (ai.status === 'error') {
        return '<div class="lo-cmt-ai is-error"><b>执行异常</b> ' + esc(ai.error || '请稍后重试') + '</div>';
      }
      return '';
    }
    function replyBoxHtml(t) {
      var rb = S.replyBox;
      if (!rb || rb.threadId !== t.id) return '';
      var key = t.id;
      var target = rb.target;
      return '<div class="lo-cmt-replybox">' +
        (target ? '<div class="lo-cmt-chip"><span>回复 ' + esc(target.author) + (target.excerpt ? '：' + esc(target.excerpt) : '') + '</span>' + ibtn('reply-untarget', '取消指定回复对象', ICON.close) + '</div>' : '') +
        '<textarea class="lo-cmt-input" rows="1" data-draft="' + esc(key) + '" placeholder="' + esc(target ? '回复 ' + target.author + '…' : '回复…') + '" aria-label="回复评论"' + (S.busy[key] ? ' disabled' : '') + '></textarea>' +
        '<div class="lo-cmt-compose-row"><button type="button" class="lo-cmt-at" data-act="at" data-draft="' + esc(key) + '">@' + esc(o.agentName) + '</button><span class="lo-cmt-hint">⏎ 发送 · ⇧⏎ 换行</span>' +
        '<button type="button" class="lo-cmt-btn" data-act="reply-cancel">取消</button>' +
        '<button type="button" class="lo-cmt-btn is-primary" data-act="reply-send"' + (S.busy[key] ? ' disabled' : '') + '>' + (S.busy[key] ? '发送中…' : '回复') + '</button></div>' +
        (S.fail[key] ? '<div class="lo-cmt-fail" role="alert"><span>发送失败：' + esc(S.fail[key]) + '</span><button type="button" class="lo-cmt-link" data-act="reply-send">重试</button></div>' : '') +
        '</div>';
    }
    function threadHtml(t, md) {
      var collapsed = isCollapsed(t);
      var n = t.replies.length;
      var shown = collapsed ? 0 : repliesShown(t);
      var fresh = newCount(t);
      var hasAgentReply = t.replies.some(function (r) { return r.author.kind === 'agent'; });
      var html = '';
      if (t.anchor && (t.anchor.label || t.anchor.quote)) {
        html += '<button type="button" class="lo-cmt-anchor"' + (act.jump ? ' data-act="jump" title="点击定位"' : ' tabindex="-1"') + '>' +
          (t.anchor.label ? '<span class="lo-cmt-anchor-label">' + esc(t.anchor.label) + '</span>' : '') +
          (t.anchor.quote ? '<span class="lo-cmt-anchor-quote">' + esc(t.anchor.quote) + '</span>' : '') + '</button>';
      }
      if (!collapsed && t.anchor && t.anchor.image && t.anchor.image.full) {
        html += '<button type="button" class="lo-cmt-shot" data-act="zoom" data-src="' + esc(t.anchor.image.full) + '" aria-label="放大查看截图"><img loading="lazy" alt="圈画截图" src="' + esc(t.anchor.image.thumb || t.anchor.image.full) + '" /></button>';
      }
      html += msgHtml(t, t.root, true, md, collapsed, shown > 0);
      if (collapsed) {
        var bits = [];
        if (n) bits.push('<span>' + svg(ICON.comment, 12) + n + ' 条回复</span>');
        if (hasAgentReply) bits.push('<span class="is-agent">✦ ' + esc(o.agentName) + ' 已回复</span>');
        if (t.ai && t.ai.status === 'running') bits.push('<span class="is-agent">✦ 处理中…</span>');
        if (t.ai && t.ai.status === 'pending_approval') bits.push('<span class="is-agent">✦ 等待放行</span>');
        if (t.resolved && t.resolvedBy) bits.push('<span class="is-ok">由 ' + esc(t.resolvedBy) + ' 解决</span>');
        if (n) bits.push('<time data-ts="' + lastAt(t) + '" data-prefix="最后回复 "></time>');
        if (fresh) bits.push('<span class="lo-cmt-newdot">' + fresh + ' 条新回复</span>');
        if (bits.length) html += '<button type="button" class="lo-cmt-meta" data-act="thread-toggle" aria-expanded="false">' + bits.join('') + '</button>';
      } else {
        if (n) {
          html += '<div class="lo-cmt-replies">';
          for (var i = 0; i < shown; i++) html += msgHtml(t, t.replies[i], false, md, false, false);
          var hidden = n - shown;
          if (hidden > 0) {
            html += '<div class="lo-cmt-branch is-toggle"><button type="button" class="lo-cmt-toggle" data-act="replies-more" aria-expanded="false">' +
              (fold.r[t.id] === 'o' ? '再显示 ' + Math.min(REPLY_PAGE, hidden) + ' 条回复' : '查看其余 ' + hidden + ' 条回复') + svg(ICON.chevron, 12) +
              (fresh ? '<span class="lo-cmt-newdot">' + fresh + ' 条新</span>' : '') + '</button></div>';
          } else if (n >= 3) {
            html += '<div class="lo-cmt-branch is-toggle"><button type="button" class="lo-cmt-toggle is-sticky" data-act="replies-less" aria-expanded="true">收起回复</button></div>';
          }
          html += '</div>';
        }
        html += aiHtml(t) + replyBoxHtml(t);
      }
      return { cls: 'lo-cmt-thread' + (t.resolved ? ' is-resolved' : '') + (collapsed ? ' is-collapsed' : ''), html: html };
    }
    function emptyHtml() {
      var base = S.filter === 'resolved' ? '暂无已解决的' + o.title : (S.filter === 'open' ? '暂无未解决的' + o.title : '暂无' + o.title);
      var hint = S.filter === 'resolved' ? '' : (o.emptyHint || ('在下方输入，键入 @' + o.agentName + ' 可让 AI 协助。'));
      return '<div class="lo-cmt-empty">' + esc(base) + (hint ? '<br/>' + esc(hint) : '') + '</div>';
    }

    // ---- rendering
    function captureFocus() {
      var a = document.activeElement;
      if (a && root.contains(a) && a.classList.contains('lo-cmt-input')) return { key: a.dataset.draft, s: a.selectionStart, e: a.selectionEnd };
      return null;
    }
    function restoreFocus(f) {
      if (!f) return;
      var ta = root.querySelector('textarea.lo-cmt-input[data-draft="' + cssEsc(f.key) + '"]');
      if (!ta || ta === document.activeElement || ta.disabled) return;
      try { ta.focus({ preventScroll: true }); ta.setSelectionRange(f.s, f.e); } catch (_) {}
    }
    function cssEsc(v) { return window.CSS && CSS.escape ? CSS.escape(v) : String(v).replace(/["\\]/g, '\\$&'); }
    function autosize(ta) {
      ta.style.height = 'auto';
      ta.style.height = Math.min(148, ta.scrollHeight + 2) + 'px';
    }
    function hydrateInputs(scope) {
      scope.querySelectorAll('textarea.lo-cmt-input').forEach(function (ta) {
        var d = drafts[ta.dataset.draft] || '';
        if (ta.value !== d && document.activeElement !== ta) ta.value = d;
        autosize(ta);
      });
    }
    function refreshTimes() {
      root.querySelectorAll('time[data-ts]').forEach(function (el) {
        var txt = (el.dataset.prefix || '') + relTime(+el.dataset.ts);
        if (el.textContent !== txt) el.textContent = txt;
      });
    }
    function measureClamps() {
      listEl.querySelectorAll('.lo-cmt-body[data-clamp]:not(.is-clamped)').forEach(function (el) {
        var limit = +el.dataset.clamp;
        if (el.scrollHeight > limit + CLAMP_SLACK) {
          el.style.setProperty('--lo-clamp', limit + 'px');
          el.classList.add('is-clamped');
          var link = el.nextElementSibling;
          if (link && link.classList.contains('lo-cmt-link')) link.hidden = false;
        }
      });
    }
    function markSeen() {
      var changed = false;
      visible().forEach(function (t) {
        if (!isCollapsed(t) && repliesShown(t) >= t.replies.length && fold.seen[t.id] !== t.replies.length) {
          fold.seen[t.id] = t.replies.length; changed = true;
        }
      });
      if (changed) saveFold();
    }
    function renderList() {
      var list = visible();
      var focus = captureFocus();
      var md = mdOpts();
      var empty = listEl.querySelector(':scope > .lo-cmt-empty');
      if (!list.length) {
        Object.keys(nodes).forEach(function (id) { delete nodes[id]; });
        listEl.innerHTML = S.loaded ? emptyHtml() : '<div class="lo-cmt-empty">正在加载…</div>';
        syncChrome(list);
        return;
      }
      if (empty) empty.remove();
      var keep = {}, prev = null;
      list.forEach(function (t) {
        var built = threadHtml(t, md);
        var node = nodes[t.id];
        if (!node) {
          node = document.createElement('article');
          node.setAttribute('role', 'listitem');
          node.dataset.id = t.id;
          nodes[t.id] = node;
        }
        var sig = built.cls + '\u0000' + built.html;
        if (node.__sig !== sig) {
          node.className = built.cls;
          node.innerHTML = built.html;
          node.__sig = sig;
          hydrateInputs(node);
        }
        var want = prev ? prev.nextSibling : listEl.firstChild;
        if (node !== want) listEl.insertBefore(node, want);
        prev = node; keep[t.id] = true;
      });
      Object.keys(nodes).forEach(function (id) { if (!keep[id]) { nodes[id].remove(); delete nodes[id]; } });
      restoreFocus(focus);
      refreshTimes();
      measureClamps();
      applyFlash();
      syncChrome(list);
      markSeen();
    }
    function applyFlash() {
      var f = S.flash;
      if (!f) return;
      S.flash = null;
      var node = nodes[f.threadId];
      if (!node) return;
      var target = f.msgId ? node.querySelector('.lo-cmt-msg[data-mid="' + cssEsc(f.msgId) + '"]') : node;
      if (!target) target = node;
      target.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
      target.classList.remove('is-flash');
      void target.offsetWidth;
      target.classList.add('is-flash');
      setTimeout(function () { target.classList.remove('is-flash'); }, 1500);
    }
    function syncChrome(list) {
      var openCount = alive().filter(function (t) { return !t.resolved; }).length;
      if (countEl) { countEl.textContent = String(openCount); countEl.hidden = openCount === 0; }
      root.querySelectorAll('[data-act="filter"]').forEach(function (b) { b.setAttribute('aria-selected', String(b.dataset.filter === S.filter)); });
      var allFolded = list.length > 0 && list.every(isCollapsed);
      foldAllBtn.hidden = list.length === 0;
      foldAllBtn.innerHTML = svg(allFolded ? ICON.unfoldAll : ICON.foldAll, 13) + '<span>' + (allFolded ? '全部展开' : '全部折叠') + '</span>';
      foldAllBtn.title = allFolded ? '全部展开' : '全部折叠';
      foldAllBtn.setAttribute('aria-label', foldAllBtn.title);
      foldAllBtn.disabled = !list.length;
      if (o.onCount && S.lastCount !== openCount) { S.lastCount = openCount; o.onCount(openCount); }
    }
    function renderDock() {
      var commentable = canComment() && !!act.create;
      var mode = commentable ? 'compose' : 'readonly';
      if (dockSlot.dataset.mode !== mode) {
        dockSlot.dataset.mode = mode;
        dockSlot.innerHTML = commentable
          ? '<div class="lo-cmt-dock"><div class="lo-cmt-chip is-anchor" hidden><span></span>' + ibtn('clear-anchor', '取消引用', ICON.close) + '</div>' +
            '<textarea class="lo-cmt-input" rows="2" data-draft="new" aria-label="输入' + esc(o.title) + '"></textarea>' +
            '<div class="lo-cmt-compose-row"><button type="button" class="lo-cmt-at" data-act="at" data-draft="new"></button><span class="lo-cmt-hint">⏎ 发送 · ⇧⏎ 换行</span>' +
            '<button type="button" class="lo-cmt-btn is-primary" data-act="new-send">发布</button></div><div class="lo-cmt-fail" role="alert" hidden><span></span><button type="button" class="lo-cmt-link" data-act="new-send">重试</button></div></div>'
          : '<div class="lo-cmt-readonly">' + (act.create ? '当前为只读，无法评论' : '') + '</div>';
        hydrateInputs(dockSlot);
      }
      if (!commentable) return;
      var ta = dockSlot.querySelector('textarea');
      ta.placeholder = '输入' + o.title + '，@ 可提及成员或 ' + o.agentName + '…';
      ta.disabled = !!S.busy.new;
      dockSlot.querySelector('.lo-cmt-at').textContent = '@' + o.agentName;
      var sendBtn = dockSlot.querySelector('[data-act="new-send"].lo-cmt-btn');
      sendBtn.disabled = !!S.busy.new;
      sendBtn.textContent = S.busy.new ? '发布中…' : '发布';
      var chip = dockSlot.querySelector('.lo-cmt-chip');
      var a = o.anchor ? ask(o.anchor, null) : null;
      chip.hidden = !(a && a.label);
      if (a && a.label) {
        chip.querySelector('span').textContent = a.label;
        chip.querySelector('.lo-cmt-ibtn').hidden = !(a.clearable && o.onClearAnchor);
      }
      var fail = dockSlot.querySelector('.lo-cmt-fail');
      fail.hidden = !S.fail.new;
      if (S.fail.new) fail.querySelector('span').textContent = '发布失败：' + S.fail.new;
    }
    function render() { renderDock(); renderList(); }

    // ---- toast / menu
    function hideToast() { clearTimeout(toastTimer); if (toastEl) { toastEl.remove(); toastEl = null; } }
    function showToast(text, actionLabel, onAction, ms) {
      hideToast();
      toastEl = document.createElement('div');
      toastEl.className = 'lo-cmt-toast';
      toastEl.setAttribute('role', 'status');
      toastEl.innerHTML = '<span></span>' + (actionLabel ? '<button type="button"></button>' : '');
      toastEl.querySelector('span').textContent = text;
      if (actionLabel) {
        var b = toastEl.querySelector('button');
        b.textContent = actionLabel;
        b.addEventListener('click', function () { hideToast(); onAction(); });
      }
      root.appendChild(toastEl);
      toastTimer = setTimeout(hideToast, ms || 2600);
    }
    function closeMenu() { if (menuEl) { menuEl.remove(); menuEl = null; } }
    function openMenu(btn, t) {
      closeMenu();
      menuEl = document.createElement('div');
      menuEl.className = 'lo-cmt-pop';
      menuEl.setAttribute('role', 'menu');
      menuEl.innerHTML =
        '<button type="button" class="lo-cmt-pop-item" role="menuitem" data-m="copy">' + svg(ICON.copy) + '<span>复制评论文本</span></button>' +
        (canRemove(t) ? '<button type="button" class="lo-cmt-pop-item is-danger" role="menuitem" data-m="remove">' + svg(ICON.trash) + '<span>删除评论</span></button>' : '');
      document.body.appendChild(menuEl);
      placePopup(menuEl, btn.getBoundingClientRect(), true);
      menuEl.addEventListener('click', function (e) {
        var it = e.target.closest('[data-m]');
        if (!it) return;
        closeMenu();
        if (it.dataset.m === 'copy') { copyText(t.root.body); showToast('已复制'); }
        else removeThread(t.id);
      });
      menuEl.addEventListener('keydown', function (e) { if (e.key === 'Escape') { closeMenu(); btn.focus(); } });
      var first = menuEl.querySelector('button');
      if (first) first.focus();
    }
    function onDocDown(e) { if (menuEl && !menuEl.contains(e.target)) closeMenu(); }
    document.addEventListener('mousedown', onDocDown, true);

    // ---- actions
    function fail(key, err) {
      S.fail[key] = (err && err.message) || String(err || '请稍后重试');
    }
    // Runs a host action; resolves true on success, false (after a toast) on failure.
    function run(promiseFn) {
      return Promise.resolve().then(promiseFn).then(function () { return true; }, function (err) {
        showToast('操作失败：' + ((err && err.message) || err));
        return false;
      });
    }
    function setThreadFold(t, collapsed) {
      fold.t[t.id] = collapsed ? 'c' : 'o';
      if (collapsed && S.replyBox && S.replyBox.threadId === t.id) S.replyBox = null;
      saveFold();
    }
    function openReply(t, msg) {
      var isRoot = !msg || msg.id === t.root.id;
      var target = isRoot ? null : { id: msg.id, author: msg.author.name, excerpt: plainText(msg.body, 60), isAgent: msg.author.kind === 'agent' };
      S.replyBox = { threadId: t.id, target: target };
      if (fold.t[t.id] === 'c') { delete fold.t[t.id]; saveFold(); }
      delete S.fail[t.id];
      var agentTarget = msg && msg.author.kind === 'agent';
      if (agentTarget && (drafts[t.id] || '').indexOf('@' + o.agentName) < 0) {
        drafts[t.id] = '@' + o.agentName + ' ' + (drafts[t.id] || '');
        saveDrafts();
      }
      S.flash = msg && !isRoot ? { threadId: t.id, msgId: msg.id } : null;
      renderList();
      var ta = root.querySelector('textarea.lo-cmt-input[data-draft="' + cssEsc(t.id) + '"]');
      if (ta) {
        ta.value = drafts[t.id] || '';
        autosize(ta);
        ta.focus({ preventScroll: true });
        try { ta.setSelectionRange(ta.value.length, ta.value.length); } catch (_) {}
        ta.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
      }
    }
    function sendReply(threadId) {
      var t = byId(threadId);
      var text = (drafts[threadId] || '').trim();
      if (!t || !text || S.busy[threadId] || !act.reply) return;
      var target = S.replyBox && S.replyBox.threadId === threadId ? S.replyBox.target : null;
      S.busy[threadId] = true; delete S.fail[threadId];
      renderList();
      var replyTo = target ? { id: target.id, author: target.author, excerpt: target.excerpt } : null;
      Promise.resolve().then(function () { return act.reply(threadId, text, replyTo, t); }).then(function () {
        delete S.busy[threadId];
        delete drafts[threadId]; saveDrafts();
        if (S.replyBox && S.replyBox.threadId === threadId) S.replyBox = null;
        fold.r[threadId] = 'o'; S.pages[threadId] = 1e6; saveFold();
        var now = byId(threadId);
        var last = now && now.replies.length ? now.replies[now.replies.length - 1] : null;
        S.flash = { threadId: threadId, msgId: last ? last.id : '' };
        renderList();
      }).catch(function (err) {
        delete S.busy[threadId];
        fail(threadId, err);
        renderList();
      });
    }
    function sendNew() {
      var text = (drafts.new || '').trim();
      if (!text || S.busy.new || !act.create) return;
      S.busy.new = true; delete S.fail.new;
      renderDock();
      Promise.resolve().then(function () { return act.create(text); }).then(function (res) {
        delete S.busy.new;
        delete drafts.new; saveDrafts();
        var ta = dockSlot.querySelector('textarea');
        if (ta) { ta.value = ''; autosize(ta); }
        if (S.filter === 'resolved') S.filter = 'open';
        if (res && res.id) S.flash = { threadId: res.id, msgId: '' };
        else listEl.scrollTop = 0;
        render();
      }).catch(function (err) {
        delete S.busy.new;
        fail('new', err);
        renderDock();
      });
    }
    function commitDelete(id, keepalive) {
      clearTimeout(S.pendingDelete[id]);
      return Promise.resolve().then(function () { return act.remove(id, { keepalive: !!keepalive }); }).then(function () {
        delete S.pendingDelete[id];
        S.threads = S.threads.filter(function (t) { return t.id !== id; });
        delete fold.t[id]; delete fold.r[id]; delete fold.seen[id]; saveFold();
        renderList();
      }).catch(function (err) {
        delete S.pendingDelete[id];
        renderList();
        showToast('删除失败：' + ((err && err.message) || err));
      });
    }
    function removeThread(id) {
      if (S.replyBox && S.replyBox.threadId === id) S.replyBox = null;
      S.pendingDelete[id] = setTimeout(function () { commitDelete(id, false); }, UNDO_MS);
      renderList();
      showToast('已删除评论', '撤销', function () {
        clearTimeout(S.pendingDelete[id]);
        delete S.pendingDelete[id];
        S.flash = { threadId: id, msgId: '' };
        renderList();
      }, UNDO_MS);
    }
    function flushDeletes() {
      Object.keys(S.pendingDelete).forEach(function (id) { commitDelete(id, true); });
    }
    window.addEventListener('pagehide', flushDeletes);
    window.addEventListener('beforeunload', flushDeletes);

    function findMsg(t, mid) {
      if (t.root.id === mid) return t.root;
      for (var i = 0; i < t.replies.length; i++) if (t.replies[i].id === mid) return t.replies[i];
      return null;
    }
    function onClick(e) {
      var el = e.target.closest('[data-act]');
      if (!el || !root.contains(el)) return;
      var a = el.dataset.act;
      var node = el.closest('.lo-cmt-thread');
      var t = node ? byId(node.dataset.id) : null;
      switch (a) {
        case 'filter': S.filter = el.dataset.filter; renderList(); listEl.scrollTop = 0; break;
        case 'fold-all': {
          var list = visible();
          var allFolded = list.length > 0 && list.every(isCollapsed);
          list.forEach(function (x) { fold.t[x.id] = allFolded ? 'o' : 'c'; });
          if (!allFolded) S.replyBox = null;
          saveFold(); renderList(); break;
        }
        case 'close': o.onClose(); break;
        case 'extra': { var x = o.extras[+el.dataset.i]; if (x && x.onClick) x.onClick(el); break; }
        case 'jump': if (t && act.jump) act.jump(t); break;
        case 'zoom': openLightbox(el.dataset.src); break;
        case 'copy-code': {
          var pre = el.parentNode.querySelector('pre');
          if (pre) { copyText(pre.textContent); el.textContent = '已复制'; setTimeout(function () { el.textContent = '复制'; }, 1200); }
          break;
        }
        case 'thread-toggle': if (t) { setThreadFold(t, !isCollapsed(t)); renderList(); } break;
        case 'replies-more':
          if (t) {
            if (fold.r[t.id] === 'o') S.pages[t.id] = (S.pages[t.id] || 1) + 1;
            else { fold.r[t.id] = 'o'; S.pages[t.id] = 1; }
            saveFold(); renderList();
          }
          break;
        case 'replies-less':
          if (t) { delete fold.r[t.id]; delete S.pages[t.id]; saveFold(); S.flash = { threadId: t.id, msgId: '' }; renderList(); }
          break;
        case 'msg-toggle': {
          var mid = el.dataset.mid;
          if (fold.m[mid] === 'o') delete fold.m[mid]; else fold.m[mid] = 'o';
          saveFold();
          if (fold.m[mid] !== 'o' && t) S.flash = { threadId: t.id, msgId: mid };
          renderList(); break;
        }
        case 'goto':
          if (t && el.dataset.mid && findMsg(t, el.dataset.mid)) {
            fold.r[t.id] = 'o'; S.pages[t.id] = 1e6; saveFold();
            S.flash = { threadId: t.id, msgId: el.dataset.mid };
            renderList();
          }
          break;
        case 'reply': if (t) openReply(t, findMsg(t, el.dataset.mid)); break;
        case 'reply-untarget': if (S.replyBox) { S.replyBox.target = null; renderList(); restoreFocus({ key: S.replyBox.threadId, s: 1e6, e: 1e6 }); } break;
        case 'reply-cancel': S.replyBox = null; renderList(); break;
        case 'reply-send': if (t) sendReply(t.id); break;
        case 'new-send': sendNew(); break;
        case 'clear-anchor': if (o.onClearAnchor) { o.onClearAnchor(); renderDock(); } break;
        case 'at': insertAgentMention(root.querySelector('textarea.lo-cmt-input[data-draft="' + cssEsc(el.dataset.draft) + '"]'), o.agentName); break;
        case 'resolve':
        case 'reopen':
          if (t) run(function () { return act.setResolved(t.id, a === 'resolve', t); }).then(function (ok) {
            if (!ok) return;
            if (a === 'resolve') { delete fold.t[t.id]; saveFold(); showToast('已标记为解决'); }
            else { fold.t[t.id] = 'o'; saveFold(); }
            renderList();
          });
          break;
        case 'menu': if (t) openMenu(el, t); break;
        case 'approve':
        case 'reject':
          run(function () { return act.approve(el.dataset.run, a === 'approve', t); });
          break;
      }
    }
    function onInput(e) {
      var ta = e.target;
      if (!ta.classList || !ta.classList.contains('lo-cmt-input')) return;
      var key = ta.dataset.draft;
      if (ta.value) drafts[key] = ta.value; else delete drafts[key];
      saveDrafts();
      autosize(ta);
    }
    function onKeydown(e) {
      var ta = e.target;
      if (!ta.classList || !ta.classList.contains('lo-cmt-input') || e.defaultPrevented) return;
      if (e.key === 'Enter' && !e.shiftKey) {
        if (e.isComposing || e.keyCode === 229) return;
        e.preventDefault();
        if (ta.dataset.draft === 'new') sendNew(); else sendReply(ta.dataset.draft);
      } else if (e.key === 'Escape' && ta.dataset.draft !== 'new') {
        e.preventDefault();
        if (S.replyBox && S.replyBox.target) { S.replyBox.target = null; renderList(); restoreFocus({ key: ta.dataset.draft, s: 1e6, e: 1e6 }); }
        else { S.replyBox = null; renderList(); }
      }
    }
    root.addEventListener('click', onClick);
    root.addEventListener('input', onInput);
    root.addEventListener('keydown', onKeydown);
    // Keep editor-level shortcuts (tool keys, slide navigation…) from firing while typing here.
    ['keydown', 'keyup', 'keypress'].forEach(function (type) {
      root.addEventListener(type, function (e) { if (e.target.classList && e.target.classList.contains('lo-cmt-input')) e.stopPropagation(); });
    });

    var timeTimer = setInterval(refreshTimes, 30000);
    var resizeObs = window.ResizeObserver ? new ResizeObserver(function () { measureClamps(); }) : null;
    if (resizeObs) resizeObs.observe(listEl);

    function announce(next) {
      var ids = {}, fresh = [];
      var me = viewer().name;
      next.forEach(function (t) {
        [t.root].concat(t.replies).forEach(function (m) {
          ids[m.id] = true;
          if (S.knownMsgs && !S.knownMsgs[m.id] && m.author.name !== me) fresh.push(m);
        });
      });
      S.knownMsgs = ids;
      if (fresh.length) liveEl.textContent = fresh.length === 1 ? fresh[0].author.name + ' 发表了新' + o.title : '有 ' + fresh.length + ' 条新' + o.title;
    }

    var api = {
      el: root,
      setThreads: function (list) {
        var next = (Array.isArray(list) ? list : []).filter(function (t) { return t && t.id && t.root; });
        announce(next);
        S.threads = next;
        S.loaded = true;
        if (next.length) pruneFold(next);
        if (S.replyBox && !byId(S.replyBox.threadId)) S.replyBox = null;
        recomputeAutoCollapse();
        render();
      },
      setAgentName: function (name) {
        if (!name || name === o.agentName) return;
        o.agentName = name;
        mentionCtx.agentName = name;
        Object.keys(nodes).forEach(function (id) { nodes[id].__sig = ''; });
        render();
      },
      // Re-read viewer / permissions / anchor from the host.
      refresh: function () { render(); },
      refreshAnchor: function () { renderDock(); },
      reveal: function (threadId, opts) {
        var t = byId(threadId);
        if (!t) return false;
        if (S.filter !== 'all' && (S.filter === 'resolved') !== t.resolved) S.filter = t.resolved ? 'all' : 'open';
        if (isCollapsed(t)) { fold.t[t.id] = 'o'; saveFold(); }
        S.flash = { threadId: threadId, msgId: '' };
        renderList();
        if (opts && opts.reply && canComment() && !t.resolved) openReply(t, null);
        return true;
      },
      focusComposer: function (text) {
        var ta = dockSlot.querySelector('textarea');
        if (!ta) return;
        if (typeof text === 'string' && text && !ta.value) { ta.value = text; drafts.new = text; saveDrafts(); autosize(ta); }
        renderDock();
        try { ta.focus({ preventScroll: true }); ta.setSelectionRange(ta.value.length, ta.value.length); } catch (_) {}
      },
      openCount: function () { return alive().filter(function (t) { return !t.resolved; }).length; },
      toast: showToast,
      flushDeletes: flushDeletes,
      destroy: function () {
        flushDeletes();
        clearInterval(timeTimer);
        if (resizeObs) resizeObs.disconnect();
        document.removeEventListener('mousedown', onDocDown, true);
        window.removeEventListener('pagehide', flushDeletes);
        window.removeEventListener('beforeunload', flushDeletes);
        closeMenu(); hideToast();
        root.remove();
      }
    };
    mentionCtx.agentName = o.agentName;
    mentionCtx.roster = function () {
      var out = roster().slice();
      S.threads.forEach(function (t) {
        [t.root].concat(t.replies).forEach(function (m) { if (m.author.kind !== 'agent') out.push({ name: m.author.name, kind: 'human', sub: '协作成员' }); });
      });
      var me = viewer().name;
      return out.filter(function (p) { return p && p.name && p.name !== me; });
    };
    render();
    return api;
  }

  // ---------------------------------------------------------------- adapters
  // GenOffice: /api/office/files/{id}/comments  →  normalized threads
  function fromOffice(comments) {
    return (comments || []).map(function (c) {
      var loc = c.locator || {};
      var quote = loc.quote || c.anchor || '';
      var label = loc.page ? '第 ' + loc.page + ' 页' : (loc.cell_ref || '');
      var ai = null;
      if (c.ai_status === 'running' || c.ai_status === 'pending_approval' || (c.ai_status === 'error' && c.ai_error)) {
        var steps = c.ai_steps || [];
        ai = { status: c.ai_status, step: steps.length ? steps[steps.length - 1] : '', error: c.ai_error || '', runId: c.ai_run_id || '' };
      }
      return {
        id: c.id,
        resolved: !!c.resolved,
        resolvedBy: c.resolved_by || '',
        anchor: quote || label ? { label: label, quote: quote } : null,
        root: { id: c.id, author: { name: c.author || '协作成员', kind: c.author_kind === 'agent' ? 'agent' : 'human' }, body: c.body || '', at: c.created_at_ms || 0 },
        replies: (c.replies || []).map(function (r) {
          return {
            id: r.id,
            author: { name: r.author || '协作成员', kind: r.author_kind === 'agent' ? 'agent' : 'human' },
            body: r.body || '', at: r.created_at_ms || 0,
            replyTo: r.reply_to_author ? { id: r.reply_to_id || '', author: r.reply_to_author, excerpt: r.reply_to_excerpt || '' } : null,
            tags: r.doc_updated ? [{ kind: 'doc_synced', version: r.doc_version || 0 }] : []
          };
        }),
        ai: ai,
        raw: c
      };
    });
  }

  // Studio: `_api/comments` threads  →  normalized threads
  function fromStudio(threads, cfg) {
    var base = (cfg && cfg.apiBase) || '';
    function msgOf(t, m) {
      var pic = m.annotation && m.annotation.picture;
      var image = null;
      if (pic && pic.file) {
        var q = base + '_api/comments/asset?thread=' + encodeURIComponent(t.id) + '&message=' + encodeURIComponent(m.id) + '&file=';
        image = { full: q + encodeURIComponent(pic.file), thumb: q + encodeURIComponent(pic.thumb || pic.file) };
      }
      var a = m.author || {};
      return {
        id: m.id,
        author: { name: a.name || '协作成员', kind: a.kind === 'agent' ? 'agent' : 'human' },
        body: m.text || '',
        at: m.at ? Date.parse(m.at) || 0 : 0,
        replyTo: m.replyTo && m.replyTo.author ? { id: m.replyTo.id || '', author: m.replyTo.author, excerpt: m.replyTo.excerpt || '' } : null,
        image: image
      };
    }
    return (threads || []).filter(function (t) { return t && t.id && Array.isArray(t.messages) && t.messages.length; }).map(function (t) {
      var msgs = t.messages.map(function (m) { return msgOf(t, m); });
      var rootMsg = msgs[0];
      var label = t.label || t.anchor || '';
      var quote = t.detail && t.detail !== label ? t.detail : '';
      var last = msgs[msgs.length - 1];
      var resolved = t.status === 'resolved';
      var waiting = !resolved && t.agent && t.agent.status === 'delivered' && last.author.kind !== 'agent';
      var anchorImage = rootMsg.image;
      rootMsg.image = null;
      return {
        id: t.id,
        resolved: resolved,
        resolvedBy: (t.resolvedBy && t.resolvedBy.name) || '',
        anchor: { label: (t.n ? '#' + t.n + (label ? ' · ' : '') : '') + label, quote: quote, image: anchorImage },
        root: rootMsg,
        replies: msgs.slice(1),
        ai: waiting ? { status: 'running', step: '已唤醒，等待回复…' } : null,
        raw: t
      };
    });
  }

  var agentNamePromise = null;
  function fetchAgentName() {
    if (!agentNamePromise) {
      agentNamePromise = fetch('/api/v1/agent/status')
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (d) { return (d && d.agent_name) || ''; })
        .catch(function () { return ''; });
    }
    return agentNamePromise;
  }

  // Studio editors share one HTTP API, so they share one adapter. The editor keeps
  // what only it knows: how to create a comment at its current anchor, how to jump
  // to a thread, and how to reload its own comment state.
  //
  //   LoComments.mountStudio(host, {
  //     viewer:  () => session.viewer,            // { name, role }
  //     canComment: () => boolean,
  //     anchor:  () => ({ label, clearable }),    // optional composer chip
  //     onClearAnchor, onClose, onCount, emptyHint, showTitle,
  //     create:  async (text) => thread,          // POST _api/comments/create with the editor's anchor
  //     reload:  async () => {},                  // re-fetch comments, then call rail.setStudioThreads(list)
  //     jump:    (rawThread) => {},
  //   })
  function attachStudioRailResizer(host) {
    var railEl = host && host.closest ? host.closest('aside.right-rail.lo-rail') : null;
    if (!railEl || railEl.dataset.loResizerInit === '1') return;
    railEl.dataset.loResizerInit = '1';
    var KEY = 'agentlite_comments_width';
    var DEF = 320;
    function maxW() { return Math.max(280, Math.min(680, Math.round(window.innerWidth * 0.45))); }
    function clampW(w) { return Math.min(maxW(), Math.max(280, Math.round(w))); }
    function applyW(w, save) {
      var v = clampW(w);
      document.documentElement.style.setProperty('--lo-rail-w', v + 'px');
      if (save) { try { localStorage.setItem(KEY, String(v)); } catch (_) {} }
      return v;
    }
    try {
      var saved = parseInt(localStorage.getItem(KEY) || '', 10);
      if (Number.isFinite(saved) && saved >= 280) applyW(saved, false);
    } catch (_) {}
    var handle = document.createElement('div');
    handle.className = 'lo-rail-resizer';
    handle.setAttribute('role', 'separator');
    handle.setAttribute('aria-orientation', 'vertical');
    handle.setAttribute('tabindex', '0');
    handle.setAttribute('aria-label', '拖拽调整评论栏宽度（双击恢复默认）');
    handle.title = '拖拽调整宽度（双击恢复默认）';
    railEl.insertBefore(handle, railEl.firstChild);
    var startX = 0, startW = DEF, active = false;
    handle.addEventListener('pointerdown', function (e) {
      if (e.button !== 0 && e.pointerType === 'mouse') return;
      active = true;
      startX = e.clientX;
      startW = railEl.getBoundingClientRect().width || DEF;
      handle.classList.add('dragging');
      document.body.classList.add('lo-rail-resizing');
      try { handle.setPointerCapture(e.pointerId); } catch (_) {}
      e.preventDefault();
    });
    handle.addEventListener('pointermove', function (e) {
      if (!active) return;
      applyW(startW + (startX - e.clientX), false);
    });
    function finish(e) {
      if (!active) return;
      active = false;
      handle.classList.remove('dragging');
      document.body.classList.remove('lo-rail-resizing');
      applyW(railEl.getBoundingClientRect().width || DEF, true);
      if (e && e.pointerId != null) { try { handle.releasePointerCapture(e.pointerId); } catch (_) {} }
    }
    handle.addEventListener('pointerup', finish);
    handle.addEventListener('pointercancel', finish);
    handle.addEventListener('dblclick', function () { applyW(DEF, true); });
    handle.addEventListener('keydown', function (e) {
      var cur = railEl.getBoundingClientRect().width || DEF;
      if (e.key === 'ArrowLeft') { e.preventDefault(); applyW(cur + 24, true); }
      else if (e.key === 'ArrowRight') { e.preventDefault(); applyW(cur - 24, true); }
      else if (e.key === 'Home') { e.preventDefault(); applyW(DEF, true); }
    });
  }

  function mountStudio(host, cfg) {
    attachStudioRailResizer(host);
    function post(path, body, keepalive) {
      return fetch(path, {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify(body),
        keepalive: !!keepalive
      }).then(function (res) {
        return res.text().then(function (text) {
          var data = {};
          try { data = text ? JSON.parse(text) : {}; } catch (_) {}
          if (!res.ok) throw new Error(data.message || ('请求失败 (' + res.status + ')'));
          return data;
        });
      });
    }
    function reload() { return cfg.reload ? cfg.reload() : undefined; }
    // The topbar identity popover renames the viewer without a reload.
    var renamedTo = '';
    window.addEventListener('lo:viewer-renamed', function (e) {
      renamedTo = (e.detail && e.detail.name) || '';
      rail.refresh();
    });
    var rail = mount(host, {
      title: cfg.title || '评论',
      showTitle: cfg.showTitle !== false,
      docKey: cfg.docKey || location.pathname,
      viewer: function () {
        var v = (cfg.viewer && cfg.viewer()) || {};
        return { name: renamedTo || v.name || '', isHost: v.role === 'owner' };
      },
      canComment: cfg.canComment || function () { return true; },
      anchor: cfg.anchor || null,
      onClearAnchor: cfg.onClearAnchor || null,
      onClose: cfg.onClose || null,
      onCount: cfg.onCount || null,
      emptyHint: cfg.emptyHint || '',
      capabilities: { reply: true, reopen: true, remove: true, approve: false },
      actions: {
        create: function (text) {
          return Promise.resolve(cfg.create(text)).then(function (thread) { return thread && thread.id ? { id: thread.id } : null; });
        },
        reply: function (threadId, text, replyTo) {
          return post('_api/comments/reply', replyTo ? { threadId: threadId, text: text, replyTo: replyTo } : { threadId: threadId, text: text }).then(reload);
        },
        setResolved: function (threadId, resolved) {
          return post('_api/comments/resolve', { threadId: threadId, resolved: resolved }).then(reload);
        },
        remove: function (threadId, opt) {
          return post('_api/comments/remove', { threadId: threadId }, opt && opt.keepalive).then(function () { if (!(opt && opt.keepalive)) return reload(); });
        },
        jump: cfg.jump ? function (t) { cfg.jump(t.raw); } : null
      }
    });
    rail.setStudioThreads = function (threads) { rail.setThreads(fromStudio(threads)); };
    fetchAgentName().then(function (name) { if (name) rail.setAgentName(name); });
    return rail;
  }

  window.LoComments = {
    __v: 1,
    mount: mount,
    mountStudio: mountStudio,
    fromOffice: fromOffice,
    fromStudio: fromStudio,
    renderMd: renderMd,
    plainText: plainText,
    identity: identity,
    railPref: railPref,
    relTime: relTime,
    insertAgentMention: insertAgentMention,
    fetchAgentName: fetchAgentName,
    openLightbox: openLightbox
  };
})();
