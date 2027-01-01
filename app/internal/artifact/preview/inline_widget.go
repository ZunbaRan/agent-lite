package preview

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const inlineWidgetCSP = baseCSP + "script-src 'unsafe-inline'; frame-src about:; frame-ancestors 'none'; sandbox allow-scripts"

// InlineWidgetGrantOptions configures a zero-network (`connect-src 'none'`)
// inline HTML widget document served over the ephemeral loopback PreviewServer
// and driven exclusively via host-pulled `mygo.EvalAs`.
type InlineWidgetGrantOptions struct {
	Source           string
	Title            string
	Dark             bool
	Expanded         bool
	InitialModelJSON []byte
	InitialPrivJSON  []byte
	Epoch            uint64
	TTL              time.Duration
}

// GrantInlineWidget wraps opts.Source in Agent Lite's zero-network inline
// widget runtime (`connect-src 'none'`, theme CSS tokens, `#__al_widget_root`
// shrink-capable ResizeObserver, 3-step `100vh` ratchet lock, `widgetState` /
// `setWidgetState` / `sendPrompt`, and `__alAwaitHostEvents` Promise queue).
func (s *PreviewServer) GrantInlineWidget(opts InlineWidgetGrantOptions) (string, error) {
	if len(opts.Source) > MaxResourceBytes {
		return "", ErrResourceTooLarge
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = maxTTL
	}
	doc := buildInlineWidgetDocument(opts)
	if len(doc) > MaxResourceBytes {
		return "", ErrResourceTooLarge
	}
	return s.grant("text/html", []byte(doc), ttl, inlineWidgetCSP)
}

// SafeJSInlineJSON encodes raw JSON bytes (or "null" if empty/invalid) so it
// can never break out of an inline `<script>` tag (`</script>`, `<!--`, U+2028/2029).
func SafeJSInlineJSON(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || !json.Valid([]byte(trimmed)) {
		return "null"
	}
	r := strings.NewReplacer(
		"<", `\u003c`,
		">", `\u003e`,
		"&", `\u0026`,
		"\u2028", `\u2028`,
		"\u2029", `\u2029`,
	)
	return r.Replace(trimmed)
}

func inlineWidgetThemeCSS(dark, expanded bool) string {
	lightVars := `--al-bg:#F8F9FB;--al-card:#FFFFFF;--al-ink:#1A1C21;--al-ink2:#44474F;--al-muted:#6E7381;` +
		`--al-border:#E2E5EC;--al-surface:#F1F3F7;--al-primary:#2563EB;--al-primary-fg:#FFFFFF;` +
		`--al-accent:#EFF4FF;--al-accent-fg:#1D4ED8;--al-ok:#16A34A;--al-warn:#D97706;--al-err:#DC2626;` +
		`--al-series-1:#2563EB;--al-series-2:#EA580C;--al-series-3:#0D9488;--al-series-4:#7C3AED;--al-series-5:#DB2777;--al-series-6:#CA8A04;` +
		`color-scheme:light;`
	darkVars := `--al-bg:#171920;--al-card:#1F222B;--al-ink:#F2F3F7;--al-ink2:#B4BAC8;--al-muted:#8A91A2;` +
		`--al-border:#313543;--al-surface:#272B36;--al-primary:#60A5FA;--al-primary-fg:#0F172A;` +
		`--al-accent:#1E293B;--al-accent-fg:#93C5FD;--al-ok:#4ADE80;--al-warn:#FBBF24;--al-err:#F87171;` +
		`--al-series-1:#60A5FA;--al-series-2:#FB923C;--al-series-3:#2DD4BF;--al-series-4:#A78BFA;--al-series-5:#F472B6;--al-series-6:#FACC15;` +
		`color-scheme:dark;`
	active := lightVars
	if dark {
		active = darkVars
	}
	bodyOverflow := `height:auto!important;min-height:0!important;margin:0!important;padding:0!important;overflow:hidden!important;`
	if expanded {
		bodyOverflow = `height:auto!important;min-height:100%!important;margin:0!important;padding:0!important;overflow-x:hidden!important;overflow-y:auto!important;`
	}
	return `<style id="__al_widget_style">` +
		`:root{` + active +
		`--background:var(--al-bg);--foreground:var(--al-ink);--card:var(--al-card);--card-foreground:var(--al-ink);` +
		`--muted:var(--al-surface);--muted-foreground:var(--al-muted);--border:var(--al-border);` +
		`--primary:var(--al-primary);--primary-foreground:var(--al-primary-fg);--accent:var(--al-accent);--accent-foreground:var(--al-accent-fg);` +
		`--destructive:var(--al-err);--viz-series-1:var(--al-series-1);--viz-series-2:var(--al-series-2);` +
		`--viz-series-3:var(--al-series-3);--viz-series-4:var(--al-series-4);--viz-series-5:var(--al-series-5);--viz-series-6:var(--al-series-6);` +
		`--font-size-base:13.5px;}` +
		`:root[data-al-theme="light"]{` + lightVars + `}` +
		`:root[data-al-theme="dark"]{` + darkVars + `}` +
		`*,*::before,*::after{box-sizing:border-box}` +
		`html,body{` + bodyOverflow +
		`background:var(--al-bg);color:var(--al-ink);font:13.5px/1.55 -apple-system,BlinkMacSystemFont,"SF Pro Text","Segoe UI","PingFang SC","Microsoft YaHei",system-ui,sans-serif;` +
		`-webkit-font-smoothing:antialiased;}` +
		`#__al_widget_root{display:flow-root;width:100%;height:auto!important;min-height:0!important;padding:12px 14px;overflow-x:hidden;}` +
		`.tabular-nums{font-variant-numeric:tabular-nums}` +
		`button,input,select,textarea{font:inherit;color:inherit}` +
		`.al-card,.card{background:var(--al-card);border:1px solid var(--al-border);border-radius:12px;padding:12px 14px;}` +
		`.al-btn,.btn{display:inline-flex;align-items:center;gap:6px;padding:5px 11px;border-radius:8px;border:1px solid var(--al-border);` +
		`background:var(--al-card);color:var(--al-ink);font-size:12.5px;font-weight:500;cursor:pointer;transition:background .12s ease,border-color .12s ease;}` +
		`.al-btn:hover,.btn:hover{background:var(--al-surface)}` +
		`.al-btn[aria-pressed="true"],.btn[aria-pressed="true"],.al-btn.is-selected,.btn.is-selected,.al-btn-primary,.btn-primary{` +
		`background:var(--al-primary);color:var(--al-primary-fg);border-color:var(--al-primary);}` +
		`svg{max-width:100%;height:auto}` +
		`</style>`
}

func buildInlineWidgetDocument(opts InlineWidgetGrantOptions) string {
	epoch := opts.Epoch
	if epoch == 0 {
		epoch = 1
	}
	modelLit := SafeJSInlineJSON(opts.InitialModelJSON)
	privLit := SafeJSInlineJSON(opts.InitialPrivJSON)
	initStateExpr := "null"
	if modelLit != "null" || privLit != "null" {
		initStateExpr = `{modelContent:` + modelLit + `,privateContent:` + privLit + `}`
	}
	modeStr := "light"
	if opts.Dark {
		modeStr = "dark"
	}

	bootstrap := `<meta charset="utf-8"><meta name="referrer" content="no-referrer">` +
		inlineWidgetThemeCSS(opts.Dark, opts.Expanded) +
		`<script>(function(){` +
		`var __epoch=` + strconv.FormatUint(epoch, 10) + `;` +
		`var __expanded=` + strconv.FormatBool(opts.Expanded) + `;` +
		`var __seq=0;` +
		`var __frozen=false;` +
		`var __lastPromptAt=0;` +
		`var __state=` + initStateExpr + `;` +
		`var __queue=[];` +
		`var __waiter=null;` +
		`var __lastReportedH=0;` +
		`var __firstStableH=0;` +
		`var __ratchetSteps=0;` +
		`var __ratchetLocked=false;` +
		`var __awaitingHostResize=false;` +
		`var __domDirtySinceHostResize=true;` +
		`var __rafScheduled=false;` +
		`try{document.documentElement.setAttribute("data-al-theme","` + modeStr + `");}catch(_){}` +
		`function __clone(v){return v===undefined||v===null?null:JSON.parse(JSON.stringify(v));}` +
		`function __utf8Bytes(s){` +
		`if(!s)return 0;` +
		`if(typeof TextEncoder==="function"){return new TextEncoder().encode(s).length;}` +
		`var n=0;for(var i=0;i<s.length;i++){var c=s.charCodeAt(i);` +
		`if(c<128){n+=1;}else if(c<2048){n+=2;}else if(c>=0xD800&&c<=0xDBFF&&i+1<s.length){var c2=s.charCodeAt(i+1);if(c2>=0xDC00&&c2<=0xDFFF){n+=4;i++;}else{n+=3;}}else{n+=3;}}` +
		`return n;` +
		`}` +
		`function __jsonDepth(v,d){` +
		`if(v===null||typeof v!=="object"){return d;}` +
		`var nd=d+1;if(nd>16){return nd;}` +
		`if(Array.isArray(v)){var m=nd;for(var i=0;i<v.length;i++){var x=__jsonDepth(v[i],nd);if(x>m)m=x;if(m>16)return m;}return m;}` +
		`var ks=Object.keys(v),m2=nd;for(var j=0;j<ks.length;j++){var y=__jsonDepth(v[ks[j]],nd);if(y>m2)m2=y;if(m2>16)return m2;}return m2;` +
		`}` +
		`function __push(ev){` +
		`ev.epoch=__epoch;` +
		`if(ev.kind==="resize"){` +
		`for(var i=__queue.length-1;i>=0;i--){if(__queue[i].kind==="resize"){__queue[i]=ev;return;}}` +
		`}` +
		`if(ev.kind==="state"){` +
		`for(var j=__queue.length-1;j>=0;j--){if(__queue[j].kind==="state"){__queue[j]=ev;return;}}` +
		`}` +
		`if(__waiter){var fn=__waiter;__waiter=null;fn([ev]);return;}` +
		`if(__queue.length<48){__queue.push(ev);}` +
		`}` +
		`Object.defineProperty(window,"__alAwaitHostEvents",{configurable:false,writable:false,value:function(){` +
		`if(__queue.length>0){var b=__queue.splice(0,__queue.length);return Promise.resolve(b);}` +
		`return new Promise(function(resolve){__waiter=resolve;});` +
		`}});` +
		`Object.defineProperty(window,"widgetState",{configurable:false,enumerable:true,get:function(){return __clone(__state);}});` +
		`window.setWidgetState=function(next){` +
		`if(__frozen){return Promise.resolve(false);}` +
		`if(next!==null&&typeof next!=="object"){return Promise.reject(new TypeError("setWidgetState expects an object or null"));}` +
		`var mc=next&&next.modelContent!==undefined?__clone(next.modelContent):null;` +
		`var pc=next&&next.privateContent!==undefined?__clone(next.privateContent):null;` +
		`if(__jsonDepth(mc,0)>16||__jsonDepth(pc,0)>16){return Promise.reject(new RangeError("widgetState exceeds max nesting depth (16)"));}` +
		`var encM=mc===null?"":JSON.stringify(mc);` +
		`var encP=pc===null?"":JSON.stringify(pc);` +
		`if((__utf8Bytes(encM)+__utf8Bytes(encP))>16384){return Promise.reject(new RangeError("widgetState exceeds 16 KiB UTF-8 limit"));}` +
		`__seq+=1;` +
		`__state=(mc===null&&pc===null)?null:{modelContent:mc,privateContent:pc};` +
		`__push({kind:"state",seq:__seq,modelContent:mc,privateContent:pc});` +
		`return Promise.resolve(true);` +
		`};` +
		`window.sendPrompt=async function(text){` +
		`if(__frozen){throw new Error("widget is suspended");}` +
		`if(typeof text!=="string"){throw new TypeError("sendPrompt expects a string");}` +
		`var trimmed=text.trim();` +
		`if(trimmed.length<1||trimmed.length>` + strconv.Itoa(maxWidgetPrompt) + `){throw new RangeError("sendPrompt length must be 1..4000");}` +
		`if(!(navigator.userActivation&&navigator.userActivation.isActive)){throw new Error("sendPrompt requires user activation");}` +
		`var now=Date.now();` +
		`if(now-__lastPromptAt<1200){throw new Error("sendPrompt debounced (1200ms)");}` +
		`__lastPromptAt=now;` +
		`var mc=__state&&__state.modelContent!==undefined?__clone(__state.modelContent):null;` +
		`__push({kind:"prompt",prompt:trimmed,modelContent:mc});` +
		`return true;` +
		`};` +
		// Codex Visualize compatibility alias so fragments using window.openai.* work seamlessly too.
		`window.openai=Object.freeze({` +
		`get widgetState(){return window.widgetState;},` +
		`setWidgetState:function(s){return window.setWidgetState(s);},` +
		`sendFollowUpMessage:function(o){return window.sendPrompt(o&&typeof o.prompt==="string"?o.prompt:String(o||""));}` +
		`});` +
		`try{Object.defineProperty(window,"setWidgetState",{configurable:false,writable:false});` +
		`Object.defineProperty(window,"sendPrompt",{configurable:false,writable:false});}catch(_){}` +
		`window.__alExportStateSnapshot=function(freeze){` +
		`if(freeze){__frozen=true;}` +
		`return {epoch:__epoch,seq:__seq,modelContent:__state?__state.modelContent:null,privateContent:__state?__state.privateContent:null};` +
		`};` +
		`window.__alSetTheme=function(dark){` +
		`var m=dark?"dark":"light";` +
		`document.documentElement.setAttribute("data-al-theme",m);` +
		`try{window.dispatchEvent(new CustomEvent("agentlite:theme",{detail:{mode:m,dark:!!dark}}));}catch(_){}` +
		`};` +
		`window.__alSetVisibility=function(vis){` +
		`try{window.dispatchEvent(new CustomEvent("agentlite:visibility",{detail:{visible:!!vis}}));}catch(_){}` +
		`};` +
		`window.__alNotifyHostResize=function(){` +
		`__awaitingHostResize=true;` +
		`__domDirtySinceHostResize=false;` +
		`};` +
		`function __measure(){` +
		`__rafScheduled=false;` +
		`if(__expanded||__ratchetLocked)return;` +
		`var root=document.getElementById("__al_widget_root")||document.body;` +
		`if(!root)return;` +
		`var rect=root.getBoundingClientRect();` +
		`var h=Math.ceil(rect.height||0);` +
		`if(h<24)return;` +
		`if(__firstStableH===0){__firstStableH=Math.min(h,640);}` +
		`if(Math.abs(h-__lastReportedH)<2)return;` +
		`if(__awaitingHostResize&&!__domDirtySinceHostResize&&h>__lastReportedH){` +
		`__ratchetSteps+=1;` +
		`if(__ratchetSteps>=3){` +
		`__ratchetLocked=true;` +
		`var lockH=__firstStableH>0?__firstStableH:Math.min(__lastReportedH||320,640);` +
		`__push({kind:"ratchet_lock",height:lockH});` +
		`return;` +
		`}` +
		`}else{` +
		`__ratchetSteps=0;` +
		`if(__domDirtySinceHostResize){__firstStableH=Math.min(h,640);}` +
		`}` +
		`__awaitingHostResize=false;` +
		`__lastReportedH=h;` +
		`__push({kind:"resize",height:h});` +
		`}` +
		`function __scheduleMeasure(){` +
		`if(__rafScheduled||__ratchetLocked)return;` +
		`__rafScheduled=true;` +
		`requestAnimationFrame(__measure);` +
		`}` +
		`function __boot(){` +
		`var root=document.getElementById("__al_widget_root")||document.body;` +
		`if(root){` +
		`if(typeof ResizeObserver==="function"){new ResizeObserver(__scheduleMeasure).observe(root);}` +
		`if(typeof MutationObserver==="function"){new MutationObserver(function(){__domDirtySinceHostResize=true;__scheduleMeasure();}).observe(root,{childList:true,subtree:true,attributes:true,characterData:true});}` +
		`}` +
		`["pointerdown","keydown","input","change","click"].forEach(function(ev){window.addEventListener(ev,function(){__domDirtySinceHostResize=true;},true);});` +
		`var h=root?Math.ceil(root.getBoundingClientRect().height||0):180;` +
		`if(h<24)h=180;` +
		`__firstStableH=Math.min(h,640);` +
		`__lastReportedH=h;` +
		`__push({kind:"ready",height:h});` +
		`requestAnimationFrame(__measure);` +
		`}` +
		`window.addEventListener("error",function(e){__push({kind:"error",message:String((e&&e.message)||"script error").slice(0,240)});});` +
		`if(document.readyState==="loading"){document.addEventListener("DOMContentLoaded",__boot,{once:true});}else{setTimeout(__boot,0);}` +
		`})();</script>`

	// Wrap source cleanly inside `#__al_widget_root` even if the model supplied full `<!doctype html><html><body>...</body></html>`.
	inner := extractInlineWidgetBody(opts.Source)
	return "<!doctype html><html><head>" + bootstrap + "</head><body><div id=\"__al_widget_root\">" + inner + "</div></body></html>"
}

// extractInlineWidgetBody normalizes either an HTML fragment or a full HTML
// document into safe body+head style/script content inside `#__al_widget_root`
// so root height measurement is never inflated by nested `<html>`/`<body>` boxes.
func extractInlineWidgetBody(src string) string {
	trimmed := strings.TrimSpace(src)
	low := strings.ToLower(trimmed)
	if !strings.Contains(low, "<html") && !strings.Contains(low, "<body") && !strings.HasPrefix(low, "<!doctype") {
		return trimmed
	}
	// Strip outer <!doctype ...>, <html ...>, </html>, <head>, </head>, <body ...>, </body> tags while preserving <style>, <script>, and visible markup in order.
	out := trimmed
	if strings.HasPrefix(strings.ToLower(out), "<!doctype") {
		if idx := strings.IndexByte(out, '>'); idx >= 0 {
			out = strings.TrimSpace(out[idx+1:])
		}
	}
	out = stripOuterDocumentTags(out)
	return out
}

func stripOuterDocumentTags(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		lt := strings.IndexByte(s[i:], '<')
		if lt < 0 {
			b.WriteString(s[i:])
			break
		}
		b.WriteString(s[i : i+lt])
		i += lt
		gt := strings.IndexByte(s[i:], '>')
		if gt < 0 {
			b.WriteString(s[i:])
			break
		}
		tag := s[i : i+gt+1]
		lowTag := strings.ToLower(strings.TrimSpace(tag))
		if isOuterDocShellTag(lowTag) {
			i += gt + 1
			continue
		}
		b.WriteString(tag)
		i += gt + 1
	}
	return b.String()
}

func isOuterDocShellTag(lowTag string) bool {
	for _, name := range []string{"html", "head", "body"} {
		if lowTag == "<"+name+">" || lowTag == "</"+name+">" ||
			strings.HasPrefix(lowTag, "<"+name+" ") || strings.HasPrefix(lowTag, "<"+name+"\t") || strings.HasPrefix(lowTag, "<"+name+"\n") || strings.HasPrefix(lowTag, "<"+name+"\r") ||
			strings.HasPrefix(lowTag, "</"+name+" ") {
			return true
		}
	}
	return false
}
