// Agent Lite Relay: the half that runs inside a page. It is injected only into
// tabs the agent opened, on demand, and answers one request at a time.
(() => {
  'use strict';
  if (globalThis.__agentLiteRelay) return;
  globalThis.__agentLiteRelay = true;

  const MAX_ELEMENTS = 300;
  const MAX_TEXT = 6000;

  // Refs carry a nonce of this document, so one from an earlier page can never
  // point at an element of this one.
  const nonce = Array.from(crypto.getRandomValues(new Uint8Array(3)), (b) => b.toString(16).padStart(2, '0')).join('');
  const refs = new Map(); // ref -> WeakRef(element)
  const refOf = new WeakMap(); // element -> ref, so refs survive snapshots
  let count = 0;

  const fail = (code, message) => {
    throw Object.assign(new Error(message), { code });
  };

  function assignRef(el) {
    let ref = refOf.get(el);
    if (!ref) {
      ref = `${nonce}-${++count}`;
      refOf.set(el, ref);
      refs.set(ref, new WeakRef(el));
    }
    return ref;
  }

  function resolve(ref) {
    const el = refs.get(ref)?.deref();
    if (!el || !el.isConnected) {
      refs.delete(ref);
      fail('stale_ref', `element ${ref} is no longer on the page; take a new snapshot`);
    }
    return el;
  }

  // ---------- describing elements ----------

  const clean = (s, max = 160) => {
    const t = String(s || '').replace(/\s+/g, ' ').trim();
    return t.length > max ? `${t.slice(0, max)}…` : t;
  };

  function roleOf(el) {
    const explicit = el.getAttribute('role');
    if (explicit) return explicit.trim().split(/\s+/)[0];
    switch (el.localName) {
      case 'a': return 'link';
      case 'button': case 'summary': return 'button';
      case 'select': return el.multiple ? 'listbox' : 'combobox';
      case 'textarea': return 'textbox';
      case 'input':
        switch (el.type) {
          case 'button': case 'submit': case 'reset': case 'image': return 'button';
          case 'checkbox': case 'radio': return el.type;
          case 'range': return 'slider';
          case 'number': return 'spinbutton';
          case 'search': return 'searchbox';
          case 'file': return 'file';
          default: return 'textbox';
        }
      default: return el.isContentEditable ? 'textbox' : 'generic';
    }
  }

  function nameOf(el) {
    const labelledBy = el.getAttribute('aria-labelledby');
    if (labelledBy) {
      const root = el.getRootNode();
      const text = labelledBy.split(/\s+/).map((id) => root.getElementById?.(id)?.textContent || '').join(' ');
      if (clean(text)) return clean(text);
    }
    const isButtonInput = el.localName === 'input' && ['button', 'submit', 'reset'].includes(el.type);
    const candidates = [
      el.getAttribute('aria-label'),
      el.labels?.length ? Array.from(el.labels, (l) => l.innerText).join(' ') : '',
      isButtonInput ? el.value || el.type : '',
      el.getAttribute('alt'),
      ['input', 'select', 'textarea'].includes(el.localName) || el.isContentEditable ? '' : el.innerText,
      el.querySelector?.('img[alt]')?.alt,
      el.getAttribute('placeholder'),
      el.getAttribute('title'),
      el.getAttribute('name'),
    ];
    for (const c of candidates) if (clean(c)) return clean(c);
    return '';
  }

  // Passwords, one-time codes and card details: never read out, and the app
  // asks the user before filling them.
  const isSensitive = (el) =>
    el.localName === 'input' &&
    (el.type === 'password' || /(^|\s)(cc-|current-password|new-password|one-time-code)/.test(el.autocomplete || ''));

  // Pressing it submits a form: also true for an icon or span inside the button.
  function submits(el) {
    const control = el.closest('button, input');
    return !!control && !!control.form && (control.type === 'submit' || control.type === 'image');
  }

  const describeTarget = (el) => ({
    url: location.href,
    role: roleOf(el),
    name: nameOf(el),
    submits: submits(el),
    sensitive: isSensitive(el),
  });

  // ---------- snapshot ----------

  const INTERACTIVE = [
    'a[href]', 'button', 'input:not([type=hidden])', 'select', 'textarea', 'summary',
    '[contenteditable=""]', '[contenteditable=true]', '[contenteditable=plaintext-only]', '[tabindex]:not([tabindex="-1"])',
    ...['button', 'link', 'checkbox', 'radio', 'switch', 'tab', 'menuitem', 'menuitemcheckbox', 'menuitemradio',
      'option', 'combobox', 'textbox', 'searchbox', 'slider', 'spinbutton', 'treeitem'].map((r) => `[role=${r}]`),
  ].join(',');

  function isVisible(el) {
    if (el.checkVisibility && !el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })) return false;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0;
  }

  // Document order, going into open shadow roots.
  function* walk(root) {
    for (const el of root.querySelectorAll('*')) {
      yield el;
      if (el.shadowRoot) yield* walk(el.shadowRoot);
    }
  }

  function snapshot() {
    const elements = [];
    let truncated = false;
    for (const el of walk(document)) {
      const heading = /^h[1-6]$/.test(el.localName);
      if (!heading && !el.matches(INTERACTIVE)) continue;
      // File inputs are usually hidden behind a styled button.
      if (!isVisible(el) && !(el.localName === 'input' && el.type === 'file')) continue;
      if (elements.length >= MAX_ELEMENTS) {
        truncated = true;
        break;
      }
      if (heading) {
        elements.push({ role: 'heading', name: clean(el.innerText) });
        continue;
      }
      const item = { ref: assignRef(el), role: roleOf(el), name: nameOf(el) };
      if (isSensitive(el)) {
        item.sensitive = true;
        item.filled = el.value !== '';
      } else if (['textbox', 'searchbox', 'spinbutton', 'slider', 'combobox'].includes(item.role)) {
        const value = el.localName === 'select' ? el.selectedOptions[0]?.label : el.value ?? el.innerText;
        if (value) item.value = clean(value);
      }
      if (el.localName === 'select') item.options = Array.from(el.options).slice(0, 40).map((o) => clean(o.label, 80));
      if (typeof el.checked === 'boolean' && ['checkbox', 'radio'].includes(el.type)) item.checked = el.checked;
      else if (el.hasAttribute('aria-checked')) item.checked = el.getAttribute('aria-checked') === 'true';
      if (el.hasAttribute('aria-expanded')) item.expanded = el.getAttribute('aria-expanded') === 'true';
      if (el.disabled || el.getAttribute('aria-disabled') === 'true') item.disabled = true;
      if (el.localName === 'a') item.href = clean(el.href, 200);
      if (submits(el)) item.submits = true;
      elements.push(item);
    }
    const text = (document.body?.innerText || '').replace(/\n{3,}/g, '\n\n').trim();
    return {
      url: location.href,
      title: document.title,
      elements,
      truncated,
      text: text.slice(0, MAX_TEXT),
      text_truncated: text.length > MAX_TEXT,
      iframes: document.querySelectorAll('iframe').length,
      scroll: { y: Math.round(scrollY), height: document.documentElement.scrollHeight, viewport: innerHeight },
    };
  }

  // ---------- actions ----------

  // The app judged, and the user may have approved, the target as it was a
  // moment ago. Act only if this is still the same thing.
  function checkExpected(el, expect) {
    const now = describeTarget(el);
    for (const key of ['url', 'role', 'name', 'submits', 'sensitive']) {
      if ((now[key] || '') !== (expect?.[key] || '')) {
        fail('changed', `the element's ${key} changed just now; take a new snapshot`);
      }
    }
    if (el.disabled || el.getAttribute('aria-disabled') === 'true') fail('disabled', 'the element is disabled');
  }

  function click(el) {
    el.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' });
    const r = el.getBoundingClientRect();
    const at = {
      bubbles: true, cancelable: true, composed: true, view: window, button: 0,
      clientX: r.left + r.width / 2, clientY: r.top + r.height / 2,
    };
    el.dispatchEvent(new PointerEvent('pointerdown', { ...at, buttons: 1, isPrimary: true, pointerType: 'mouse' }));
    el.dispatchEvent(new MouseEvent('mousedown', { ...at, buttons: 1 }));
    el.focus?.({ preventScroll: true });
    el.dispatchEvent(new PointerEvent('pointerup', { ...at, isPrimary: true, pointerType: 'mouse' }));
    el.dispatchEvent(new MouseEvent('mouseup', at));
    if (el.click) el.click();
    else el.dispatchEvent(new MouseEvent('click', at)); // SVG
    return { clicked: true };
  }

  // Frameworks track the value property on the instance; the prototype's
  // setter gets past that, as real typing does.
  function setValue(el, value) {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), 'value').set.call(el, value);
    el.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true, inputType: 'insertText' }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
  }

  function type(el, { text, append, submit }) {
    const isField = el.localName === 'textarea' ||
      (el.localName === 'input' && !['button', 'submit', 'reset', 'image', 'checkbox', 'radio', 'file'].includes(el.type));
    if (!isField && !el.isContentEditable) fail('not_editable', 'this element does not take text');
    if (el.readOnly) fail('not_editable', 'this field is read-only');
    el.scrollIntoView({ block: 'center', behavior: 'instant' });
    el.focus({ preventScroll: true });
    let verified;
    if (isField) {
      const want = append ? el.value + text : text;
      setValue(el, want);
      verified = el.value === want;
    } else {
      const selection = getSelection();
      selection.selectAllChildren(el);
      if (append) selection.collapseToEnd();
      if (text) document.execCommand('insertText', false, text);
      else document.execCommand('delete');
      verified = clean(el.innerText, Infinity).includes(clean(text, Infinity));
    }
    if (submit) {
      if (el.form) {
        el.form.requestSubmit();
      } else {
        const enter = { key: 'Enter', code: 'Enter', keyCode: 13, which: 13, bubbles: true, cancelable: true, composed: true };
        for (const kind of ['keydown', 'keypress', 'keyup']) el.dispatchEvent(new KeyboardEvent(kind, enter));
      }
    }
    return { typed: true, verified, submitted: !!submit };
  }

  function select(el, { value }) {
    if (el.localName !== 'select') fail('not_select', 'this is not a select element; click it and its option instead');
    const options = Array.from(el.options);
    const option = options.find((o) => o.value === value) || options.find((o) => clean(o.label) === clean(value));
    if (!option) fail('no_option', `no option ${JSON.stringify(value)}`);
    if (option.disabled) fail('disabled', 'that option is disabled');
    option.selected = true;
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
    return { selected: clean(option.label) };
  }

  function upload(el, { file }) {
    if (el.localName !== 'input' || el.type !== 'file') fail('not_file_input', 'this is not a file input');
    const bytes = Uint8Array.from(atob(file.data), (c) => c.charCodeAt(0));
    const transfer = new DataTransfer();
    transfer.items.add(new File([bytes], file.name));
    el.files = transfer.files;
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
    return { uploaded: file.name, bytes: bytes.length };
  }

  function scroll({ ref, delta_x: dx = 0, delta_y: dy = 0 }) {
    if (!ref) {
      window.scrollBy({ left: dx, top: dy, behavior: 'instant' });
    } else {
      const el = resolve(ref);
      if (dx || dy) el.scrollBy({ left: dx, top: dy, behavior: 'instant' });
      else el.scrollIntoView({ block: 'center', behavior: 'instant' });
    }
    return { y: Math.round(scrollY), height: document.documentElement.scrollHeight, viewport: innerHeight };
  }

  const actions = { click, type, select, upload };

  function handle(method, params) {
    if (method === 'snapshot') return snapshot();
    if (method === 'scroll') return scroll(params);
    const el = resolve(params.ref);
    if (method === 'probe') return describeTarget(el);
    checkExpected(el, params.expect);
    return actions[method](el, params);
  }

  chrome.runtime.onMessage.addListener((msg, sender, reply) => {
    if (sender.id !== chrome.runtime.id || msg?.relay !== 1) return false;
    try {
      reply({ result: handle(msg.method, msg.params || {}) });
    } catch (err) {
      reply({ error: { code: err.code || 'failed', message: String(err.message || err) } });
    }
    return false;
  });
})();
