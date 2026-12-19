package oabridge

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
	"github.com/google/uuid"
)

// CheckFinding represents one project validation error/warning/info.
type CheckFinding struct {
	File    string `json:"file"`
	Level   string `json:"level"` // "error" | "warning" | "info"
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// StoredEdit represents one JSONL line in `sheet/edits.jsonl`.
type StoredEdit struct {
	Revision int    `json:"revision"`
	V        int    `json:"v"`
	Base     int    `json:"base"`
	Ops      []any  `json:"ops"`
	OpID     string `json:"opId,omitempty"`
	By       string `json:"by"`
	At       string `json:"at"`
}

// ChartCodeError represents a chart widget syntax/rule error.
type ChartCodeError struct {
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Message string `json:"message"`
}

// SheetWidget represents one `sheet/widgets/<id>.json` record.
type SheetWidget struct {
	ID        string           `json:"id"`
	Code      string           `json:"code"`
	Pub       int              `json:"pub"`
	Published *string          `json:"published"`
	Errors    []ChartCodeError `json:"errors"`
	At        string           `json:"at"`
}

// RecordedSheetEdit is returned by recordEdits in sheets-core.
type RecordedSheetEdit struct {
	V              int   `json:"v"`
	Ops            []any `json:"ops"`
	ChangedNothing []int `json:"changedNothing,omitempty"`
}

// coresVM runs `oa_cores.bundle.js` in a thread-safe pure-Go goja runtime,
// bridged directly to `wasmSheetsEngine` (wazero).
type coresVM struct {
	mu      sync.Mutex
	vm      *goja.Runtime
	startAt time.Time
	wasm    *wasmSheetsEngine
}

var (
	globalCoresOnce sync.Once
	globalCoresVM   *coresVM
	globalCoresErr  error
)

func getCoresVM() (*coresVM, error) {
	globalCoresOnce.Do(func() {
		globalCoresVM, globalCoresErr = newCoresVM()
	})
	return globalCoresVM, globalCoresErr
}

const coresRuntimePolyfillsJS = `
(function(g) {
  if (typeof g.globalThis === 'undefined') g.globalThis = g;
  if (typeof g.atob === 'undefined') {
    g.atob = function(s) { return __goAtob(String(s)); };
  }
  if (typeof g.btoa === 'undefined') {
    g.btoa = function(s) { return __goBtoa(String(s)); };
  }
  if (typeof g.console === 'undefined') {
    g.console = { log: function(){}, warn: function(){}, error: function(){}, info: function(){} };
  }
  if (typeof g.performance === 'undefined') {
    g.performance = { now: function() { return __goPerfNow(); } };
  }
  if (typeof g.crypto === 'undefined') {
    g.crypto = {
      randomUUID: function() { return __goRandomUUID(); },
      getRandomValues: function(arr) {
        var b = __goRandomBytes(arr.byteLength || arr.length || 0);
        var u8 = new Uint8Array(arr.buffer || arr, arr.byteOffset || 0, arr.byteLength || arr.length || 0);
        for (var i = 0; i < u8.length; i++) u8[i] = b[i];
        return arr;
      }
    };
  }
  if (typeof g.TextEncoder === 'undefined') {
    g.TextEncoder = function TextEncoder() {};
    g.TextEncoder.prototype.encode = function(str) {
      var arr = __goUTF8Encode(String(str == null ? '' : str));
      var out = new Uint8Array(arr.length);
      for (var i = 0; i < arr.length; i++) out[i] = arr[i];
      return out;
    };
    g.TextEncoder.prototype.encodeInto = function(str, dest) {
      var enc = this.encode(str);
      var n = Math.min(enc.length, dest.length);
      for (var i = 0; i < n; i++) dest[i] = enc[i];
      return { read: String(str).length, written: n };
    };
  }
  if (typeof g.TextDecoder === 'undefined') {
    g.TextDecoder = function TextDecoder() {};
    g.TextDecoder.prototype.decode = function(input) {
      if (!input) return '';
      var u8 = input instanceof Uint8Array
        ? input
        : (input.buffer ? new Uint8Array(input.buffer, input.byteOffset || 0, input.byteLength) : new Uint8Array(input));
      return __goUTF8Decode(Array.from(u8));
    };
  }
  if (typeof g.structuredClone === 'undefined') {
    g.structuredClone = function(v) {
      return v === undefined ? undefined : JSON.parse(JSON.stringify(v));
    };
  }
  if (typeof g.URLSearchParams === 'undefined') {
    g.URLSearchParams = function URLSearchParams(init) {
      this._pairs = [];
      if (typeof init === 'string') {
        var s = init.charAt(0) === '?' ? init.slice(1) : init;
        if (s) {
          var parts = s.split('&');
          for (var i = 0; i < parts.length; i++) {
            var eq = parts[i].indexOf('=');
            if (eq < 0) this._pairs.push([decodeURIComponent(parts[i].replace(/\+/g, ' ')), '']);
            else this._pairs.push([decodeURIComponent(parts[i].slice(0, eq).replace(/\+/g, ' ')), decodeURIComponent(parts[i].slice(eq + 1).replace(/\+/g, ' '))]);
          }
        }
      }
    };
    g.URLSearchParams.prototype.get = function(k) {
      for (var i = 0; i < this._pairs.length; i++) if (this._pairs[i][0] === k) return this._pairs[i][1];
      return null;
    };
    g.URLSearchParams.prototype.set = function(k, v) {
      var found = false;
      var next = [];
      for (var i = 0; i < this._pairs.length; i++) {
        if (this._pairs[i][0] === k) {
          if (!found) { next.push([k, String(v)]); found = true; }
        } else next.push(this._pairs[i]);
      }
      if (!found) next.push([k, String(v)]);
      this._pairs = next;
    };
    g.URLSearchParams.prototype.has = function(k) { return this.get(k) !== null; };
    g.URLSearchParams.prototype.toString = function() {
      return this._pairs.map(function(p) { return encodeURIComponent(p[0]) + '=' + encodeURIComponent(p[1]); }).join('&');
    };
  }
  if (typeof g.URL === 'undefined') {
    g.URL = function URL(input, base) {
      var parsed = __goParseURL(String(input), base == null ? '' : String(base));
      if (parsed.error) throw new TypeError(parsed.error);
      this.href = parsed.href;
      this.protocol = parsed.protocol;
      this.host = parsed.host;
      this.hostname = parsed.hostname;
      this.port = parsed.port;
      this.pathname = parsed.pathname;
      this.search = parsed.search;
      this.hash = parsed.hash;
      this.origin = parsed.origin;
      this.username = parsed.username || '';
      this.password = parsed.password || '';
      this.searchParams = new g.URLSearchParams(this.search);
    };
    g.URL.prototype.toString = function() { return this.href; };
    g.URL.canParse = function(input, base) {
      var parsed = __goParseURL(String(input), base == null ? '' : String(base));
      return !parsed.error;
    };
  }
  Number.prototype.toLocaleString = function(locales, opts) {
    if (!isFinite(this)) return String(this);
    var n = Number(this);
    var s = (opts && typeof opts.maximumFractionDigits === 'number')
      ? n.toFixed(Math.min(20, Math.max(0, opts.maximumFractionDigits)))
      : String(n);
    var parts = s.split('.');
    parts[0] = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ',');
    return parts.join('.');
  };
  if (typeof g.Intl === 'undefined') {
    g.Intl = {};
  }
  if (typeof g.Intl.NumberFormat === 'undefined') {
    g.Intl.NumberFormat = function(locale, opts) { this._opts = opts || {}; };
    g.Intl.NumberFormat.prototype.format = function(n) { return Number(n).toLocaleString('en-US', this._opts); };
    g.Intl.NumberFormat.prototype.resolvedOptions = function() { return { locale: 'en-US' }; };
  }
  if (typeof g.Intl.Collator === 'undefined') {
    g.Intl.Collator = function() {};
    g.Intl.Collator.prototype.compare = function(a, b) { a = String(a); b = String(b); return a < b ? -1 : (a > b ? 1 : 0); };
  }
  if (typeof g.Intl.DateTimeFormat === 'undefined') {
    g.Intl.DateTimeFormat = function(locale, opts) {
      this._tz = (opts && opts.timeZone) || 'UTC';
    };
    g.Intl.DateTimeFormat.prototype.resolvedOptions = function() {
      return { locale: 'en-US', timeZone: this._tz || 'UTC' };
    };
    g.Intl.DateTimeFormat.prototype.formatToParts = function(d) {
      var dt = d instanceof Date ? d : new Date(d || Date.now());
      var pad = function(n, w) { var s = String(n); while (s.length < (w || 2)) s = '0' + s; return s; };
      return [
        { type: 'year', value: String(dt.getUTCFullYear()) },
        { type: 'literal', value: '-' },
        { type: 'month', value: pad(dt.getUTCMonth() + 1) },
        { type: 'literal', value: '-' },
        { type: 'day', value: pad(dt.getUTCDate()) },
        { type: 'literal', value: ' ' },
        { type: 'hour', value: pad(dt.getUTCHours()) },
        { type: 'literal', value: ':' },
        { type: 'minute', value: pad(dt.getUTCMinutes()) },
        { type: 'literal', value: ':' },
        { type: 'second', value: pad(dt.getUTCSeconds()) }
      ];
    };
    g.Intl.DateTimeFormat.prototype.format = function(d) {
      var dt = d instanceof Date ? d : new Date(d || Date.now());
      return dt.toISOString();
    };
  }
})(this);
`

const coresBridgeHelpersJS = `
var __OABridge = (function() {
  var C = __OACores;
  var sheetsRawEngine = {
    utilityJson: function(reqJson) { return __goWasmUtilityJson(String(reqJson)); },
    functionDescriptionsJson: function() { return __goWasmFunctionDescsJson(); },
    session: function() {
      var ptr = __goWasmSessionNew();
      return {
        answerJson: function(reqJson) { return __goWasmSessionAnswerJson(ptr, String(reqJson)); },
        answerWithCells: function(reqJson, take) {
          var res = __goWasmSessionAnswerCells(ptr, String(reqJson));
          if (take && res.blocks) {
            for (var i = 0; i < res.blocks.length; i++) {
              var blk = res.blocks[i];
              take(new Uint8Array(blk.bytes || []), blk.meta || '');
            }
          }
          return res.json;
        },
        free: function() {
          if (ptr) {
            __goWasmSessionFree(ptr);
            ptr = 0;
          }
        }
      };
    }
  };

  var sheetsEngine = C.sheets.engineOf(sheetsRawEngine);
  var engineDesc = C.sheets.describeEngine(sheetsEngine);

  function toMap(obj) {
    var m = new Map();
    if (obj && typeof obj === 'object') {
      var keys = Object.keys(obj);
      for (var i = 0; i < keys.length; i++) m.set(keys[i], String(obj[keys[i]]));
    }
    return m;
  }

  function loadSessionAt(edits, at) {
    var session = sheetsEngine.session();
    var limit = (typeof at === 'number') ? at : edits.length;
    var ops = [];
    for (var i = 0; i < limit && i < edits.length; i++) {
      var e = edits[i];
      if (e && Array.isArray(e.ops)) {
        for (var j = 0; j < e.ops.length; j++) ops.push(e.ops[j]);
      }
    }
    if (ops.length > 0) {
      var ans = session.answer({ kind: 'apply', ops: ops });
      if (ans.kind !== 'applied') {
        session.free();
        throw new Error('Failed to load workbook at revision ' + limit + ': ' + String(ans.refusal || ans.kind));
      }
    }
    return { session: session, ops: ops, revision: limit };
  }

  function computeWorkbook(edits, timeZone, at) {
    var loaded = loadSessionAt(edits, at);
    var session = loaded.session;
    var clock = C.sheets.clockReading(timeZone || null);
    session.answer(Object.assign({ kind: 'receiveClockReading' }, clock));
    var unfinished = true;
    for (var step = 0; step < 50000; step++) {
      if (session.answer({ kind: 'calculate' }).calculation !== 'unfinished') {
        unfinished = false;
        break;
      }
    }
    var wb = C.sheets.workbookOf(session.answer({ kind: 'readWorkbook' }));
    if (!wb) {
      session.free();
      throw new Error('Engine did not read workbook back');
    }
    var fullWb = Object.assign({ locale: engineDesc.localeOfANewWorkbook }, wb, { revision: loaded.revision });
    return { workbook: fullWb, session: session, ops: loaded.ops, unfinished: unfinished };
  }

  return {
    engineInfo: function() {
      return { newest: engineDesc.newest, locale: engineDesc.localeOfANewWorkbook };
    },
    clockReading: function(tz) {
      return C.sheets.clockReading(tz || null);
    },
    personId: function(id) {
      return C.sheets.personId(String(id));
    },
    scaffold: function(type, title) {
      if (type === 'design') {
        return { contentDir: 'project', files: { 'canvas.json': C.design.serializeCanvas(C.design.emptyCanvas(title)) } };
      }
      if (type === 'design-system') {
        return { contentDir: 'project', files: { 'design-system.json': JSON.stringify(C.designSystem.emptySystemIndex(title), null, 2) + '\n' } };
      }
      if (type === 'slides') {
        var files = {
          'deck.json': C.slides.serializeDeckIndex(C.slides.newDeckIndex(title, new Date(), { source: true }))
        };
        files[C.slides.DECK_CSS_FILE] = C.slides.NEW_DECK_STYLESHEET;
        return { contentDir: 'project', files: files };
      }
      if (type === 'whiteboard') {
        var wf = {};
        wf[C.whiteboard.BOARD_META_PATH + '.json'] = JSON.stringify({ v: 1, title: title, order: [] }) + '\n';
        wf[C.whiteboard.BOARD_INKS_PATH + '.json'] = JSON.stringify({ colors: {} }) + '\n';
        return { contentDir: 'db', files: wf };
      }
      return null;
    },
    checkProject: function(type, filesObj, blobIds, filePaths) {
      var filesMap = toMap(filesObj);
      var blobSet = new Set(Array.isArray(blobIds) ? blobIds : []);
      var pathSet = new Set(Array.isArray(filePaths) ? filePaths : []);
      var blobExists = function(id) { return blobSet.has(String(id)); };
      if (type === 'design') {
        return C.design.checkDesignProject(filesMap, { blobExists: blobExists });
      }
      if (type === 'design-system') {
        return C.designSystem.checkDesignSystem(filesMap, blobExists);
      }
      if (type === 'slides') {
        var exists = function(ref) {
          var m = /^\/?_blob\/([0-9a-f]{32})$/.exec(String(ref));
          if (m) return blobExists(m[1]);
          var p = String(ref).replace(/^\/+/, '');
          if (p.split('/').indexOf('..') >= 0) return false;
          var full = p.indexOf('project/') === 0 ? p : ('project/' + p);
          return pathSet.has(full);
        };
        return C.slides.checkSlidesProject(filesMap, { exists: exists });
      }
      if (type === 'whiteboard') {
        var docs = new Map();
        var findings = [];
        filesMap.forEach(function(text, docPath) {
          var fileLabel = docPath.slice(-1) === '/' ? ('db/' + docPath) : ('db/' + docPath + '.json');
          try {
            var val = JSON.parse(text);
            if (!val || typeof val !== 'object' || Array.isArray(val)) {
              findings.push({ file: fileLabel, level: 'error', message: 'A document is a JSON object.' });
            } else {
              docs.set(docPath, val);
            }
          } catch (_) {
            findings.push({ file: fileLabel, level: 'error', message: 'Not valid JSON.' });
          }
        });
        var more = C.whiteboard.checkBoardDocuments(docs, {
          describe: function(p) { return p.slice(-1) === '/' ? ('db/' + p) : ('db/' + p + '.json'); },
          blobExists: blobExists
        });
        for (var i = 0; i < more.length; i++) {
          findings.push({
            file: more[i].path.slice(-1) === '/' ? ('db/' + more[i].path) : ('db/' + more[i].path + '.json'),
            level: more[i].level,
            message: more[i].message
          });
        }
        return findings;
      }
      return [];
    },
    generateDesignSystem: function(filesObj, fallbackTitle) {
      return C.designSystem.generateSystemFiles({
        files: toMap(filesObj),
        fallbackTitle: fallbackTitle || undefined
      });
    },
    validateChartCode: function(code) {
      var errs = C.sheets.chartCodeErrors(String(code));
      var mod = '';
      if (!errs || errs.length === 0) {
        try { mod = C.sheets.chartModule(String(code)); } catch (_) { mod = ''; }
      }
      var errTexts = (errs || []).map(function(e) { return C.sheets.chartCodeErrorText(e); });
      return { errors: errs || [], errorTexts: errTexts, module: mod };
    },
    sheetAgentRead: function(editsJson, timeZone, payloadJson, atRev, publishedWidgetsObj) {
      var edits = JSON.parse(editsJson) || [];
      var payload = payloadJson ? JSON.parse(payloadJson) : { kind: 'readSheets' };
      var computed = computeWorkbook(edits, timeZone, atRev == null ? undefined : atRev);
      try {
        if (payload && typeof payload === 'object') {
          if (!payload.kind) {
            payload.kind = (payload.range || payload.ranges) ? 'readCells' : 'readSheets';
          }
          if ((payload.kind === 'readCells' || payload.kind === 'readCellFormats') && !payload.sheet) {
            var allS = C.sheets.sheetsOf(computed.workbook);
            if (allS && allS[0]) payload.sheet = allS[0].name;
          }
          if (payload.kind === 'readCells') {
            payload = { kind: 'readCells', sheet: payload.sheet, range: payload.range };
            if (!payload.range) delete payload.range;
          }
        }
        var charts;
        var before = computed.ops;
        var reader = function(sheets) {
          if (!charts) {
            charts = new C.sheets.ChartReader(computed.workbook, sheets, function(more) {
              return C.sheets.undeleted(sheetsEngine, before.concat(more));
            });
          }
          return charts;
        };
        var ans = C.sheets.readWorkbook(payload, {
          workbook: computed.workbook,
          answer: function(req) { return computed.session.answer(req); },
          utility: function(req) { return sheetsEngine.utility(req); },
          calculationTookTooLong: computed.unfinished,
          timeZone: timeZone || null,
          charts: function(view, sheets) { return reader(sheets).chartsOf(view); },
          interactive: function(view, sheets) { return reader(sheets).interactiveOf(view); }
        });
        return JSON.stringify(ans);
      } finally {
        computed.session.free();
      }
    },
    sheetRecordEdits: function(editsJson, agentEditsJson, actorId, widgetsMapObj) {
      var edits = JSON.parse(editsJson) || [];
      var rawAgentEdits = JSON.parse(agentEditsJson) || [];
      function normColor(c) {
        if (typeof c === 'string') {
          var s = c.trim().toLowerCase();
          if (s === 'none' || s === 'transparent' || s === '') return { kind: 'none' };
          if (/^#[0-9a-f]{6}$/.test(s)) return { kind: 'rgb', hex: s };
          if (/^#[0-9a-f]{3}$/.test(s)) return { kind: 'rgb', hex: '#' + s[1] + s[1] + s[2] + s[2] + s[3] + s[3] };
          var hues = ['gray','red','orange','yellow','green','teal','blue','purple','magenta'];
          if (hues.indexOf(s) >= 0) return { kind: 'standard', hue: s, shade: 200 };
        }
        if (c && typeof c === 'object' && !c.kind) {
          if (typeof c.hex === 'string') return { kind: 'rgb', hex: c.hex.trim().toLowerCase() };
          if (typeof c.color === 'string') return normColor(c.color);
          if (c.hue && c.shade) return { kind: 'standard', hue: String(c.hue), shade: Number(c.shade) };
        }
        return c;
      }
      var agentEdits = Array.isArray(rawAgentEdits) ? rawAgentEdits.map(function(ed) {
        if (!ed || typeof ed !== 'object') return ed;
        var out = Object.assign({}, ed);
        if (out.kind === 'writeCells' && Array.isArray(out.rows)) {
          var maxW = 0;
          var cleaned = out.rows.map(function(r) {
            var row = Array.isArray(r) ? r.map(function(v) { return v === '' ? null : v; }) : [r === '' ? null : r];
            if (row.length > maxW) maxW = row.length;
            return row;
          });
          out.rows = cleaned.map(function(row) {
            while (row.length < maxW) row.push(null);
            return row;
          });
        } else if (out.kind === 'setNumberFormat') {
          out = {
            kind: 'formatCells',
            sheet: out.sheet,
            ranges: out.ranges || (out.range ? [out.range] : ['A1']),
            format: { numberFormat: typeof out.format === 'string' ? { pattern: out.format } : out.format }
          };
        } else if (out.kind === 'formatCells') {
          if (!out.ranges && out.range) {
            out.ranges = Array.isArray(out.range) ? out.range : [out.range];
          }
          delete out.range;
          if (out.format && typeof out.format === 'object') {
            var fmt = Object.assign({}, out.format);
            if (typeof fmt.numberFormat === 'string') fmt.numberFormat = { pattern: fmt.numberFormat };
            if ('align' in fmt) {
              fmt.alignment = Object.assign({ horizontal: fmt.align }, fmt.alignment || {});
              delete fmt.align;
            }
            var fontKeys = ['bold', 'italic', 'underline', 'strikethrough', 'size', 'fontSize', 'color'];
            fontKeys.forEach(function(fk) {
              if (fk in fmt) {
                fmt.font = Object.assign({}, fmt.font || {});
                var destKey = fk === 'fontSize' ? 'size' : fk;
                if (!(destKey in fmt.font)) fmt.font[destKey] = fmt[fk];
                delete fmt[fk];
              }
            });
            if (fmt.font && typeof fmt.font === 'object' && 'fontSize' in fmt.font) {
              fmt.font = Object.assign({}, fmt.font);
              if (!('size' in fmt.font)) fmt.font.size = fmt.font.fontSize;
              delete fmt.font.fontSize;
            }
            if ('fillColor' in fmt) fmt.fillColor = normColor(fmt.fillColor);
            if (fmt.font && typeof fmt.font === 'object' && 'color' in fmt.font) {
              fmt.font = Object.assign({}, fmt.font, { color: normColor(fmt.font.color) });
            }
            if (fmt.border && typeof fmt.border === 'object') {
              var nb = {};
              ['top', 'bottom', 'left', 'right'].forEach(function(side) {
                if (fmt.border[side] && typeof fmt.border[side] === 'object') {
                  var bs = Object.assign({}, fmt.border[side]);
                  if ('color' in bs) bs.color = normColor(bs.color);
                  nb[side] = bs;
                }
              });
              fmt.border = nb;
            }
            out.format = fmt;
          }
        }
        return out;
      }) : rawAgentEdits;
      var steps = edits.map(function(e) { return e.ops; });
      var widgetLookup = {
        get: function(id) { return widgetsMapObj && widgetsMapObj[id] ? widgetsMapObj[id] : null; }
      };
      var changedNothing = [];
      var recorded = C.sheets.recordEdits(
        {
          engine: sheetsEngine,
          steps: steps,
          newest: engineDesc.newest,
          localeOfANewWorkbook: engineDesc.localeOfANewWorkbook,
          widgets: widgetLookup,
          person: C.sheets.personId(String(actorId || 'owner'))
        },
        function(ctx) {
          changedNothing = C.sheets.applyEdits(agentEdits, ctx).changedNothing;
        }
      );
      if (!recorded) return JSON.stringify({ recorded: null, changedNothing: changedNothing });
      return JSON.stringify({ recorded: { v: recorded.v, ops: recorded.ops }, changedNothing: changedNothing });
    },
    sheetExportCSV: function(editsJson, sheetName) {
      var edits = JSON.parse(editsJson) || [];
      var computed = computeWorkbook(edits, null, undefined);
      try {
        var sheets = C.sheets.sheetsOf(computed.workbook);
        var picked = sheetName ? C.sheets.pickSheet(sheets, sheetName) : sheets[0];
        if (!picked) throw new Error('Workbook has no sheets');
        var csv = C.sheets.csvOf(picked);
        return JSON.stringify({ filename: picked.name + '.csv', csv: String(csv || '') });
      } finally {
        computed.session.free();
      }
    },
    sheetExportXLSXParts: function(editsJson, title, publishedWidgetsObj) {
      var edits = JSON.parse(editsJson) || [];
      var computed = computeWorkbook(edits, null, undefined);
      try {
        var sheets = C.sheets.sheetsOf(computed.workbook);
        var firstSheetName = sheets && sheets[0] ? sheets[0].name : 'Sheet1';
        var charts = C.sheets.xlsxChartsOf(
          computed.workbook,
          function(req) { return computed.session.answer(req); },
          function(id) { return publishedWidgetsObj && publishedWidgetsObj[id] ? publishedWidgetsObj[id] : null; }
        );
        var req = C.sheets.xlsxRequest(charts);
        var ans = computed.session.answer(req);
        var parts = C.sheets.xlsxPartsOf(ans);
        if (!parts) throw new Error('Engine did not produce xlsx parts');
        var fname = C.sheets.xlsxFileName(title || 'Workbook', firstSheetName);
        return JSON.stringify({ filename: fname, parts: parts });
      } finally {
        computed.session.free();
      }
    },
    sheetVersions: function(editsJson, namedRevs) {
      var edits = JSON.parse(editsJson) || [];
      var namedSet = new Set(Array.isArray(namedRevs) ? namedRevs : []);
      return JSON.stringify(C.sheets.versionsOf(edits, namedSet));
    }
  };
})();
`

func newCoresVM() (*coresVM, error) {
	wasmEng, err := getWasmSheetsEngine()
	if err != nil {
		return nil, err
	}
	bundle, err := coresBundleBytes()
	if err != nil {
		return nil, err
	}
	vm := goja.New()
	c := &coresVM{
		vm:      vm,
		startAt: time.Now(),
		wasm:    wasmEng,
	}

	_ = vm.Set("__goPerfNow", func() float64 {
		return float64(time.Since(c.startAt).Microseconds()) / 1000.0
	})
	_ = vm.Set("__goAtob", func(s string) string {
		s = strings.TrimSpace(s)
		if rem := len(s) % 4; rem != 0 {
			s += strings.Repeat("=", 4-rem)
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			raw, err = base64.URLEncoding.DecodeString(s)
			if err != nil {
				panic(vm.NewTypeError("InvalidCharacterError: atob failed"))
			}
		}
		// Latin-1 binary string per WHATWG atob spec
		runes := make([]rune, len(raw))
		for i, b := range raw {
			runes[i] = rune(b)
		}
		return string(runes)
	})
	_ = vm.Set("__goBtoa", func(s string) string {
		runes := []rune(s)
		raw := make([]byte, len(runes))
		for i, r := range runes {
			if r > 255 {
				panic(vm.NewTypeError("InvalidCharacterError: btoa out of Latin1 range"))
			}
			raw[i] = byte(r)
		}
		return base64.StdEncoding.EncodeToString(raw)
	})
	_ = vm.Set("__goRandomUUID", func() string {
		return uuid.NewString()
	})
	_ = vm.Set("__goRandomBytes", func(n int) []int {
		if n <= 0 {
			return []int{}
		}
		b := make([]byte, n)
		_, _ = rand.Read(b)
		out := make([]int, n)
		for i, v := range b {
			out[i] = int(v)
		}
		return out
	})
	_ = vm.Set("__goUTF8Encode", func(s string) []int {
		b := []byte(s)
		out := make([]int, len(b))
		for i, v := range b {
			out[i] = int(v)
		}
		return out
	})
	_ = vm.Set("__goUTF8Decode", func(arr []int) string {
		b := make([]byte, len(arr))
		for i, v := range arr {
			b[i] = byte(v & 0xff)
		}
		return string(b)
	})
	_ = vm.Set("__goParseURL", func(raw, base string) map[string]any {
		var u *url.URL
		var perr error
		if base != "" {
			bu, berr := url.Parse(base)
			if berr != nil {
				return map[string]any{"error": berr.Error()}
			}
			ref, rerr := url.Parse(raw)
			if rerr != nil {
				return map[string]any{"error": rerr.Error()}
			}
			u = bu.ResolveReference(ref)
		} else {
			u, perr = url.Parse(raw)
			if perr != nil {
				return map[string]any{"error": perr.Error()}
			}
			if u.Scheme == "" {
				return map[string]any{"error": "Invalid URL: " + raw}
			}
		}
		protocol := u.Scheme + ":"
		hostname := u.Hostname()
		port := u.Port()
		pathname := u.EscapedPath()
		if pathname == "" && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "file") {
			pathname = "/"
		}
		search := ""
		if u.RawQuery != "" {
			search = "?" + u.RawQuery
		}
		hash := ""
		if u.Fragment != "" {
			hash = "#" + u.Fragment
		}
		origin := "null"
		if u.Scheme == "http" || u.Scheme == "https" {
			origin = u.Scheme + "://" + u.Host
		}
		var username, password string
		if u.User != nil {
			username = u.User.Username()
			password, _ = u.User.Password()
		}
		return map[string]any{
			"href":     u.String(),
			"protocol": protocol,
			"host":     u.Host,
			"hostname": hostname,
			"port":     port,
			"pathname": pathname,
			"search":   search,
			"hash":     hash,
			"origin":   origin,
			"username": username,
			"password": password,
		}
	})

	// Bind WASM sheets primitives
	_ = vm.Set("__goWasmUtilityJson", func(req string) string {
		ans, err := wasmEng.UtilityJSON(req)
		if err != nil {
			panic(vm.NewGoError(err))
		}
		return ans
	})
	_ = vm.Set("__goWasmFunctionDescsJson", func() string {
		ans, err := wasmEng.FunctionDescriptionsJSON()
		if err != nil {
			panic(vm.NewGoError(err))
		}
		return ans
	})
	_ = vm.Set("__goWasmSessionNew", func() uint32 {
		ptr, err := wasmEng.NewSession()
		if err != nil {
			panic(vm.NewGoError(err))
		}
		return ptr
	})
	_ = vm.Set("__goWasmSessionFree", func(ptr uint32) {
		wasmEng.FreeSession(ptr)
	})
	_ = vm.Set("__goWasmSessionAnswerJson", func(ptr uint32, req string) string {
		ans, err := wasmEng.SessionAnswerJSON(ptr, req)
		if err != nil {
			panic(vm.NewGoError(err))
		}
		return ans
	})
	_ = vm.Set("__goWasmSessionAnswerCells", func(ptr uint32, req string) map[string]any {
		var blocks []map[string]any
		ans, err := wasmEng.SessionAnswerWithCells(ptr, req, func(raw []byte, meta string) {
			ints := make([]int, len(raw))
			for i, b := range raw {
				ints[i] = int(b)
			}
			blocks = append(blocks, map[string]any{
				"bytes": ints,
				"meta":  meta,
			})
		})
		if err != nil {
			panic(vm.NewGoError(err))
		}
		return map[string]any{
			"json":   ans,
			"blocks": blocks,
		}
	})

	if _, err := vm.RunScript("polyfills.js", coresRuntimePolyfillsJS); err != nil {
		return nil, fmt.Errorf("run goja polyfills: %w", err)
	}
	if _, err := vm.RunScript("oa_cores.bundle.js", string(bundle)); err != nil {
		return nil, fmt.Errorf("load oa_cores.bundle.js: %w", err)
	}
	if _, err := vm.RunScript("oa_bridge.js", coresBridgeHelpersJS); err != nil {
		return nil, fmt.Errorf("init oa_bridge.js: %w", err)
	}
	return c, nil
}

func (c *coresVM) callBridge(method string, args ...any) (goja.Value, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	bridgeVal := c.vm.Get("__OABridge")
	if bridgeVal == nil || goja.IsUndefined(bridgeVal) {
		return nil, errors.New("__OABridge not initialized")
	}
	obj := bridgeVal.ToObject(c.vm)
	fnVal := obj.Get(method)
	fn, ok := goja.AssertFunction(fnVal)
	if !ok {
		return nil, fmt.Errorf("__OABridge.%s is not a function", method)
	}
	jsArgs := make([]goja.Value, len(args))
	for i, a := range args {
		jsArgs[i] = c.vm.ToValue(a)
	}
	return fn(obj, jsArgs...)
}

func (c *coresVM) EngineInfo() (newest int, locale string, err error) {
	val, err := c.callBridge("engineInfo")
	if err != nil {
		return 0, "", err
	}
	var res struct {
		Newest int    `json:"newest"`
		Locale string `json:"locale"`
	}
	b, _ := json.Marshal(val.Export())
	if err := json.Unmarshal(b, &res); err != nil {
		return 0, "", err
	}
	return res.Newest, res.Locale, nil
}

func (c *coresVM) ClockReading(tz string) map[string]any {
	val, err := c.callBridge("clockReading", tz)
	if err != nil {
		return map[string]any{"epochMillis": time.Now().UnixMilli()}
	}
	if m, ok := val.Export().(map[string]any); ok {
		return m
	}
	return map[string]any{"epochMillis": time.Now().UnixMilli()}
}

func (c *coresVM) PersonID(id string) string {
	val, err := c.callBridge("personId", id)
	if err != nil {
		return id
	}
	return val.String()
}

func (c *coresVM) Scaffold(artType, title string) (string, map[string]string, error) {
	if artType == "verify" {
		doc := map[string]any{
			"v":     1,
			"title": title,
			"spec": map[string]any{
				"label": "设计定稿 / Spec",
				"url":   "",
				"file":  "",
				"image": "",
			},
			"build": map[string]any{
				"label": "实现产物 / Live Build",
				"url":   "",
				"file":  "",
				"image": "",
			},
			"checks":   []any{},
			"evidence": []any{},
		}
		raw, _ := json.MarshalIndent(doc, "", "  ")
		return "project", map[string]string{"verify.json": string(raw) + "\n"}, nil
	}
	if artType == "sheets" {
		meta := map[string]any{
			"id":        uuid.NewString(),
			"createdAt": time.Now().UTC().Format(time.RFC3339),
			"title":     strings.TrimSpace(title),
		}
		raw, _ := json.MarshalIndent(meta, "", "  ")
		return "sheet", map[string]string{"sheet.json": string(raw) + "\n"}, nil
	}
	val, err := c.callBridge("scaffold", artType, title)
	if err != nil {
		return "", nil, err
	}
	var out struct {
		ContentDir string            `json:"contentDir"`
		Files      map[string]string `json:"files"`
	}
	b, _ := json.Marshal(val.Export())
	if err := json.Unmarshal(b, &out); err != nil {
		return "", nil, err
	}
	return out.ContentDir, out.Files, nil
}

func (c *coresVM) CheckProject(artType string, files map[string]string, blobIDs []string, projectPaths []string) ([]CheckFinding, error) {
	if artType == "verify" {
		raw, ok := files["verify.json"]
		if !ok {
			return []CheckFinding{{File: "project/verify.json", Level: "error", Message: "Missing project/verify.json."}}, nil
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			return []CheckFinding{{File: "project/verify.json", Level: "error", Message: "project/verify.json is not valid JSON: " + err.Error()}}, nil
		}
		return nil, nil
	}
	val, err := c.callBridge("checkProject", artType, files, blobIDs, projectPaths)
	if err != nil {
		return nil, err
	}
	var findings []CheckFinding
	b, _ := json.Marshal(val.Export())
	if err := json.Unmarshal(b, &findings); err != nil {
		return nil, err
	}
	return findings, nil
}

func (c *coresVM) GenerateDesignSystem(files map[string]string, fallbackTitle string) (map[string]*string, error) {
	val, err := c.callBridge("generateDesignSystem", files, fallbackTitle)
	if err != nil {
		return nil, err
	}
	var out map[string]*string
	b, _ := json.Marshal(val.Export())
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *coresVM) ValidateChartCode(code string) ([]ChartCodeError, []string, string, error) {
	val, err := c.callBridge("validateChartCode", code)
	if err != nil {
		return nil, nil, "", err
	}
	var out struct {
		Errors     []ChartCodeError `json:"errors"`
		ErrorTexts []string         `json:"errorTexts"`
		Module     string           `json:"module"`
	}
	b, _ := json.Marshal(val.Export())
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, nil, "", err
	}
	return out.Errors, out.ErrorTexts, out.Module, nil
}

func (c *coresVM) SheetAgentRead(edits []StoredEdit, timeZone string, payload any, atRev *int, publishedWidgets map[string]string) (map[string]any, error) {
	editsJSON, _ := json.Marshal(edits)
	var payloadJSON string
	if payload != nil {
		b, _ := json.Marshal(payload)
		payloadJSON = string(b)
	}
	var atArg any
	if atRev != nil {
		atArg = *atRev
	}
	val, err := c.callBridge("sheetAgentRead", string(editsJSON), timeZone, payloadJSON, atArg, publishedWidgets)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(val.String()), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *coresVM) SheetRecordEdits(edits []StoredEdit, agentEdits any, actorID string, widgets map[string]SheetWidget) (*RecordedSheetEdit, []int, error) {
	editsJSON, _ := json.Marshal(edits)
	agentEditsJSON, _ := json.Marshal(agentEdits)
	val, err := c.callBridge("sheetRecordEdits", string(editsJSON), string(agentEditsJSON), actorID, widgets)
	if err != nil {
		return nil, nil, err
	}
	var out struct {
		Recorded       *RecordedSheetEdit `json:"recorded"`
		ChangedNothing []int              `json:"changedNothing"`
	}
	if err := json.Unmarshal([]byte(val.String()), &out); err != nil {
		return nil, nil, err
	}
	return out.Recorded, out.ChangedNothing, nil
}

func (c *coresVM) SheetExportCSV(edits []StoredEdit, sheetName string) (string, string, error) {
	editsJSON, _ := json.Marshal(edits)
	val, err := c.callBridge("sheetExportCSV", string(editsJSON), sheetName)
	if err != nil {
		return "", "", err
	}
	var out struct {
		Filename string `json:"filename"`
		CSV      string `json:"csv"`
	}
	if err := json.Unmarshal([]byte(val.String()), &out); err != nil {
		return "", "", err
	}
	return out.Filename, out.CSV, nil
}

func (c *coresVM) SheetExportXLSX(edits []StoredEdit, title string, publishedWidgets map[string]string) (string, []byte, error) {
	editsJSON, _ := json.Marshal(edits)
	val, err := c.callBridge("sheetExportXLSXParts", string(editsJSON), title, publishedWidgets)
	if err != nil {
		return "", nil, err
	}
	var out struct {
		Filename string `json:"filename"`
		Parts    []struct {
			Path string `json:"path"`
			XML  string `json:"xml"`
		} `json:"parts"`
	}
	if err := json.Unmarshal([]byte(val.String()), &out); err != nil {
		return "", nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, flate.BestCompression)
	})
	for _, part := range out.Parts {
		fw, zerr := zw.Create(part.Path)
		if zerr != nil {
			return "", nil, zerr
		}
		if _, zerr := fw.Write([]byte(part.XML)); zerr != nil {
			return "", nil, zerr
		}
	}
	if err := zw.Close(); err != nil {
		return "", nil, err
	}
	return out.Filename, buf.Bytes(), nil
}
