(function () {
  'use strict';
  if (window.__AL_DC_SUPPORT__) return;
  window.__AL_DC_SUPPORT__ = true;

  class DCLogic {
    constructor(props) { this.props = Object.assign({}, props); this.state = this.state || {}; }
    setState(patch) {
      const next = typeof patch === 'function' ? patch(this.state) : patch;
      if (next && typeof next === 'object') {
        this.state = Object.assign({}, this.state, next);
        if (typeof this.__dcRender === 'function') this.__dcRender();
      }
    }
    renderVals() { return Object.assign({}, this.props, this.state); }
  }
  window.DCLogic = DCLogic;

  function lookup(scope, expr) {
    const s = String(expr || '').trim();
    if (!s) return undefined;
    if (s === 'true') return true;
    if (s === 'false') return false;
    const neg = s[0] === '!';
    let cur = scope;
    for (const p of (neg ? s.slice(1).trim() : s).split('.')) {
      if (cur == null) { cur = undefined; break; }
      cur = cur[p];
    }
    return neg ? !cur : cur;
  }

  const interp = (str, scope) => String(str).replace(/\{\{\s*([^{}]+?)\s*\}\}/g, (_, e) => {
    const v = lookup(scope, e);
    return v == null || typeof v === 'function' ? '' : String(v);
  });

  function bindTree(node, scope, comp) {
    if (node.nodeType === 3) {
      if (node.nodeValue && node.nodeValue.includes('{{')) node.nodeValue = interp(node.nodeValue, scope);
      return;
    }
    if (node.nodeType !== 1) return;
    const tag = node.tagName.toLowerCase();
    if (tag === 'sc-if') {
      const ok = lookup(scope, (node.getAttribute('value') || '').replace(/^\{\{|\}\}$/g, ''));
      if (!ok) { node.remove(); return; }
      const f = document.createDocumentFragment();
      while (node.firstChild) { const c = node.firstChild; f.appendChild(c); bindTree(c, scope, comp); }
      node.replaceWith(f);
      return;
    }
    if (tag === 'sc-for') {
      const arr = lookup(scope, (node.getAttribute('list') || '').replace(/^\{\{|\}\}$/g, ''));
      const asKey = node.getAttribute('as') || 'item';
      const f = document.createDocumentFragment();
      if (Array.isArray(arr)) {
        arr.forEach((item, index) => {
          const sub = Object.assign({}, scope, { [asKey]: item, index });
          Array.from(node.childNodes).forEach((ch) => { const cl = ch.cloneNode(true); f.appendChild(cl); bindTree(cl, sub, comp); });
        });
      }
      node.replaceWith(f);
      return;
    }
    for (const attr of Array.from(node.attributes)) {
      if (/^on[a-z]+$/i.test(attr.name)) {
        const m = /^\{\{\s*([^{}]+?)\s*\}\}$/.exec(attr.value.trim()) || /^([A-Za-z_$][\w$]*)\s*\(\s*\)$/.exec(attr.value.trim());
        const fn = m && (lookup(scope, m[1]) || (comp && typeof comp[m[1]] === 'function' ? comp[m[1]].bind(comp) : null));
        if (typeof fn === 'function') { node.removeAttribute(attr.name); node.addEventListener(attr.name.slice(2).toLowerCase(), (e) => fn(e)); continue; }
      }
      if (attr.value.includes('{{')) node.setAttribute(attr.name, interp(attr.value, scope));
    }
    for (const ch of Array.from(node.childNodes)) bindTree(ch, scope, comp);
  }

  function bootLegacyDC() {
    const root = document.querySelector('x-dc');
    if (!root) return;
    root.querySelectorAll('helmet').forEach((h) => { Array.from(h.children).forEach((el) => document.head.appendChild(el)); h.remove(); });
    const tpl = document.createElement('template');
    tpl.innerHTML = root.innerHTML;
    let comp = null;
    const props = {};
    const sc = document.querySelector('script[data-dc-script]');
    if (sc) {
      try {
        for (const [k, v] of Object.entries(JSON.parse(sc.getAttribute('data-props') || '{}'))) {
          if (k !== '$preview') props[k] = (v && typeof v === 'object' && 'default' in v) ? v.default : v;
        }
      } catch (_) {}
      try {
        const code = sc.textContent || '';
        const m = /class\s+([A-Za-z_$][\w$]*)\s+extends\s+DCLogic/.exec(code);
        const Cls = new Function('DCLogic', code + '\n;return ' + (m ? m[1] : '(typeof Component!=="undefined"?Component:null)') + ';')(DCLogic);
        if (typeof Cls === 'function') comp = new Cls(props);
      } catch (_) {}
    }
    const render = () => {
      const vals = comp ? Object.assign({}, props, comp.state, comp.renderVals ? comp.renderVals() : {}) : props;
      const clone = tpl.content.cloneNode(true);
      Array.from(clone.childNodes).forEach((n) => bindTree(n, vals, comp));
      root.innerHTML = '';
      root.appendChild(clone);
    };
    if (comp) comp.__dcRender = render;
    render();
  }

  window.addEventListener('message', (ev) => {
    const d = ev && ev.data;
    if (!d || d.__alDesign !== 'inspectAt') return;
    const el = document.elementFromPoint(Number(d.x) || 0, Number(d.y) || 0) || document.body;
    const r = el.getBoundingClientRect();
    const cls = Array.from(el.classList || []).slice(0, 2).join('.');
    const tag = el.tagName.toLowerCase() + (el.id ? '#' + el.id : (cls ? '.' + cls : ''));
    window.parent.postMessage({
      __alDesign: 'inspected', reqId: d.reqId, board: d.board,
      selector: el.id ? '#' + CSS.escape(el.id) : tag,
      badge: tag + ' · ' + Math.round(r.width) + '×' + Math.round(r.height),
      text: String(el.innerText || el.getAttribute('alt') || '').trim().slice(0, 120),
      rect: { x: r.left, y: r.top, w: r.width, h: r.height }
    }, '*');
  });

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', bootLegacyDC, { once: true });
  else bootLegacyDC();
})();
