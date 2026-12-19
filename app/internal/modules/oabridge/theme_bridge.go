package oabridge

import (
	"encoding/json"
	"strings"
)

// NormalizeHostSkin maps Agent Lite Theme 2.0 skin names to canonical IDs.
// Empty string means "follow browser/OS prefers-color-scheme" (used for LAN guests).
func NormalizeHostSkin(skin string) string {
	switch strings.ToLower(strings.TrimSpace(skin)) {
	case "paper", "light":
		return "paper"
	case "softdark", "soft-dark":
		return "softdark"
	case "dark", "deepink":
		return "dark"
	case "glass", "frosted":
		return "glass"
	default:
		return ""
	}
}

// IsDarkHostSkin reports whether the Agent Lite skin uses a dark surface palette.
func IsDarkHostSkin(skin string) bool {
	s := NormalizeHostSkin(skin)
	return s == "dark" || s == "softdark"
}

// StudioBackgroundForSkin returns the exact WebView container background hex
// matching Agent Lite's Theme 2.0 skin so there is zero white/black flash on mount.
func StudioBackgroundForSkin(skin string) string {
	switch NormalizeHostSkin(skin) {
	case "softdark":
		return "#1E1E22"
	case "dark":
		return "#15161B"
	case "glass":
		return "#EEF1F8"
	default:
		return "#F3F4F9"
	}
}

// agentLiteStudioThemeCSS harmonizes the chrome of all 6 Studio editors
// (`design`, `design-system`, `slides`, `sheets`, `whiteboard`, and `verify`)
// with Agent Lite's Quiet-M3E Theme 2.0 skins (`paper`, `softdark`, `dark`, `glass`).
// Specificity `html:root[data-theme][data-al-skin="..."]` (0,3,1) cleanly outranks
// dynamically appended Vite chunk stylesheets (`:root[data-theme="dark"]` at 0,2,0)
// without `!important`, while keeping user-authored artboard/slide iframes untouched.
const agentLiteStudioThemeCSS = `<style id="__agentlite_studio_theme__">
:root {
  --font-sans: "Inter", -apple-system, BlinkMacSystemFont, "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", system-ui, sans-serif;
}
/* 1. 纸面 (Quiet M3E Bright - paper) */
html:root[data-al-skin="paper"],
html:root[data-theme][data-al-skin="paper"],
html:root[data-mode][data-al-skin="paper"] {
  color-scheme: light;
  --open-artifacts-canvas: #F3F4F9;
  --open-artifacts-surface: #FFFFFF;
  --open-artifacts-surface-2: #EDEFF5;
  --open-artifacts-hover: rgba(26, 28, 33, 0.055);
  --open-artifacts-line: #E2E4EA;
  --open-artifacts-line-strong: #CDD1DC;
  --open-artifacts-fg: #1A1C21;
  --open-artifacts-fg-muted: #44474F;
  --open-artifacts-fg-subtle: #6B6E77;
  --open-artifacts-accent: #335CBD;
  --open-artifacts-accent-fg: #FFFFFF;
  --open-artifacts-accent-soft: rgba(51, 92, 189, 0.12);
  --open-artifacts-select: #335CBD;
  --open-artifacts-danger: #B8563A;
  --open-artifacts-warning: #8C5311;
  --open-artifacts-success: #166534;
  --dc-card: #FFFFFF;
  --dc-fg: #1A1C21;
  --dc-muted: #6B6E77;
  --dc-secondary: #44474F;
  --dc-line: #E2E4EA;
  --dc-sep: #E2E4EA;
  --dc-pressed: rgba(51, 92, 189, 0.12);
  --dc-pressed-fg: #335CBD;
  --chrome-card: #FFFFFF;
  --chrome-fg: #1A1C21;
  --chrome-muted: #6B6E77;
  --chrome-secondary: #44474F;
  --chrome-line: #E2E4EA;
  --chrome-sep: #E2E4EA;
  --chrome-stage: #EDEFF5;
  --chrome-pressed: rgba(51, 92, 189, 0.12);
  --chrome-pressed-fg: #335CBD;
  --color-chrome-accent: #335CBD;
  --wbc-card: #FFFFFF;
  --wbc-fg: #1A1C21;
  --wbc-muted: #6B6E77;
  --wbc-line: #E2E4EA;
  --wbc-pressed: rgba(51, 92, 189, 0.12);
  --wbc-pressed-fg: #335CBD;
  --wb-paper: #F8F9FC;
  --wb-ink: #1A1C21;
  --wb-grid: rgba(26, 28, 33, 0.032);
  --wb-select: #335CBD;
  --wb-select-soft: rgba(51, 92, 189, 0.12);
  --ui-ink: #1A1C21;
  --ui-text-secondary: #44474F;
  --ui-text-muted: #6B6E77;
  --ui-page-bg: #F3F4F9;
  --ui-surface-0: #F3F4F9;
  --ui-surface-1: #F8F9FC;
  --ui-surface-2: #FFFFFF;
  --ui-surface-3: #FFFFFF;
  --ui-surface-panel: #FFFFFF;
  --ui-surface-popover: #FFFFFF;
  --ui-fill-accent: #335CBD;
  --ui-fill-accent-hover: #284C9E;
  --ui-on-accent: #FFFFFF;
  --bg: #F3F4F9;
  --surface: #FFFFFF;
  --surface-subtle: #EDEFF5;
  --ink: #1A1C21;
  --muted: #44474F;
  --line: #E2E4EA;
  --accent: #335CBD;
  --accent-ink: #FFFFFF;
  --pass: #146C38;
  --pass-bg: #DDF3E4;
  --reject: #A62922;
  --reject-bg: #FCE8E6;
  --warn: #7A4708;
  --warn-bg: #FDECC8;
}

/* 2. 柔暗 (Alma-calibrated Cool Blue-Slate Soft Dark - softdark) */
html:root[data-al-skin="softdark"],
html:root[data-theme][data-al-skin="softdark"],
html:root[data-mode][data-al-skin="softdark"] {
  color-scheme: dark;
  --open-artifacts-canvas: #1E1E22;
  --open-artifacts-surface: #242429;
  --open-artifacts-surface-2: #2A2A2F;
  --open-artifacts-hover: rgba(226, 226, 231, 0.075);
  --open-artifacts-line: #333339;
  --open-artifacts-line-strong: #42424B;
  --open-artifacts-fg: #E2E2E7;
  --open-artifacts-fg-muted: #B9B9C1;
  --open-artifacts-fg-subtle: #96969F;
  --open-artifacts-accent: #96B5EE;
  --open-artifacts-accent-fg: #15161B;
  --open-artifacts-accent-soft: rgba(150, 181, 238, 0.16);
  --open-artifacts-select: #96B5EE;
  --open-artifacts-danger: #F28B82;
  --open-artifacts-warning: #FDE073;
  --open-artifacts-success: #86EBC0;
  --dc-card: #242429;
  --dc-fg: #E2E2E7;
  --dc-muted: #96969F;
  --dc-secondary: #B9B9C1;
  --dc-line: #333339;
  --dc-sep: #333339;
  --dc-pressed: rgba(150, 181, 238, 0.16);
  --dc-pressed-fg: #96B5EE;
  --chrome-card: #242429;
  --chrome-fg: #E2E2E7;
  --chrome-muted: #96969F;
  --chrome-secondary: #B9B9C1;
  --chrome-line: #333339;
  --chrome-sep: #333339;
  --chrome-stage: #1E1E22;
  --chrome-pressed: rgba(150, 181, 238, 0.16);
  --chrome-pressed-fg: #96B5EE;
  --color-chrome-accent: #96B5EE;
  --wbc-card: #242429;
  --wbc-fg: #E2E2E7;
  --wbc-muted: #96969F;
  --wbc-line: #333339;
  --wbc-pressed: rgba(150, 181, 238, 0.16);
  --wbc-pressed-fg: #96B5EE;
  --wb-paper: #1E1E22;
  --wb-ink: #E2E2E7;
  --wb-grid: rgba(255, 255, 255, 0.038);
  --wb-select: #96B5EE;
  --wb-select-soft: rgba(150, 181, 238, 0.16);
  --ui-ink: #E2E2E7;
  --ui-text-secondary: #B9B9C1;
  --ui-text-muted: #96969F;
  --ui-page-bg: #1E1E22;
  --ui-surface-0: #1E1E22;
  --ui-surface-1: #222226;
  --ui-surface-2: #242429;
  --ui-surface-3: #2A2A2F;
  --ui-surface-panel: #242429;
  --ui-surface-popover: #2A2A2F;
  --ui-fill-accent: #96B5EE;
  --ui-fill-accent-hover: #ADC6F5;
  --ui-on-accent: #15161B;
  --bg: #1E1E22;
  --surface: #242429;
  --surface-subtle: #2A2A2F;
  --ink: #E2E2E7;
  --muted: #B9B9C1;
  --line: #333339;
  --accent: #96B5EE;
  --accent-ink: #15161B;
  --pass: #86EBC0;
  --pass-bg: rgba(52, 211, 153, 0.18);
  --reject: #FACAC5;
  --reject-bg: rgba(242, 139, 130, 0.20);
  --warn: #FDE073;
  --warn-bg: rgba(251, 191, 36, 0.18);
}

/* 3. 深墨 (Dark Ink - dark) */
html:root[data-al-skin="dark"],
html:root[data-theme][data-al-skin="dark"],
html:root[data-mode][data-al-skin="dark"] {
  color-scheme: dark;
  --open-artifacts-canvas: #15161B;
  --open-artifacts-surface: #1F2027;
  --open-artifacts-surface-2: #252730;
  --open-artifacts-hover: rgba(242, 243, 247, 0.075);
  --open-artifacts-line: rgba(255, 255, 255, 0.09);
  --open-artifacts-line-strong: #3F4350;
  --open-artifacts-fg: #F2F3F7;
  --open-artifacts-fg-muted: #A6ACBC;
  --open-artifacts-fg-subtle: #788092;
  --open-artifacts-accent: #8FAEE6;
  --open-artifacts-accent-fg: #15161B;
  --open-artifacts-accent-soft: rgba(143, 174, 230, 0.16);
  --open-artifacts-select: #8FAEE6;
  --open-artifacts-danger: #F09C82;
  --open-artifacts-warning: #FCD34D;
  --open-artifacts-success: #7EE7B8;
  --dc-card: #1F2027;
  --dc-fg: #F2F3F7;
  --dc-muted: #788092;
  --dc-secondary: #A6ACBC;
  --dc-line: rgba(255, 255, 255, 0.09);
  --dc-sep: rgba(255, 255, 255, 0.09);
  --dc-pressed: rgba(143, 174, 230, 0.16);
  --dc-pressed-fg: #8FAEE6;
  --chrome-card: #1F2027;
  --chrome-fg: #F2F3F7;
  --chrome-muted: #788092;
  --chrome-secondary: #A6ACBC;
  --chrome-line: rgba(255, 255, 255, 0.09);
  --chrome-sep: rgba(255, 255, 255, 0.09);
  --chrome-stage: #15161B;
  --chrome-pressed: rgba(143, 174, 230, 0.16);
  --chrome-pressed-fg: #8FAEE6;
  --color-chrome-accent: #8FAEE6;
  --wbc-card: #1F2027;
  --wbc-fg: #F2F3F7;
  --wbc-muted: #788092;
  --wbc-line: rgba(255, 255, 255, 0.09);
  --wbc-pressed: rgba(143, 174, 230, 0.16);
  --wbc-pressed-fg: #8FAEE6;
  --wb-paper: #15161B;
  --wb-ink: #F2F3F7;
  --wb-grid: rgba(255, 255, 255, 0.038);
  --wb-select: #8FAEE6;
  --wb-select-soft: rgba(143, 174, 230, 0.16);
  --ui-ink: #F2F3F7;
  --ui-text-secondary: #A6ACBC;
  --ui-text-muted: #788092;
  --ui-page-bg: #15161B;
  --ui-surface-0: #15161B;
  --ui-surface-1: #1B1C22;
  --ui-surface-2: #1F2027;
  --ui-surface-3: #252730;
  --ui-surface-panel: #1F2027;
  --ui-surface-popover: #252730;
  --ui-fill-accent: #8FAEE6;
  --ui-fill-accent-hover: #A9C2F0;
  --ui-on-accent: #15161B;
  --bg: #15161B;
  --surface: #1F2027;
  --surface-subtle: #252730;
  --ink: #F2F3F7;
  --muted: #A6ACBC;
  --line: #2E313D;
  --accent: #8FAEE6;
  --accent-ink: #15161B;
  --pass: #7EE7B8;
  --pass-bg: rgba(52, 211, 153, 0.18);
  --reject: #FAD0C3;
  --reject-bg: rgba(240, 156, 130, 0.20);
  --warn: #FCD34D;
  --warn-bg: rgba(251, 191, 36, 0.18);
}

/* 4. 磨砂 (Frosted Glass - glass) */
html:root[data-al-skin="glass"],
html:root[data-theme][data-al-skin="glass"],
html:root[data-mode][data-al-skin="glass"] {
  color-scheme: light;
  --open-artifacts-canvas: #EEF1F8;
  --open-artifacts-surface: rgba(255, 255, 255, 0.88);
  --open-artifacts-surface-2: rgba(237, 239, 245, 0.78);
  --open-artifacts-hover: rgba(26, 28, 33, 0.055);
  --open-artifacts-line: rgba(215, 220, 232, 0.82);
  --open-artifacts-line-strong: rgba(186, 192, 208, 0.92);
  --open-artifacts-fg: #1A1C21;
  --open-artifacts-fg-muted: #44474F;
  --open-artifacts-fg-subtle: #6B6E77;
  --open-artifacts-accent: #335CBD;
  --open-artifacts-accent-fg: #FFFFFF;
  --open-artifacts-accent-soft: rgba(51, 92, 189, 0.12);
  --open-artifacts-select: #335CBD;
  --dc-card: rgba(255, 255, 255, 0.88);
  --dc-fg: #1A1C21;
  --dc-muted: #6B6E77;
  --dc-secondary: #44474F;
  --dc-line: rgba(215, 220, 232, 0.82);
  --chrome-card: rgba(255, 255, 255, 0.88);
  --chrome-fg: #1A1C21;
  --chrome-muted: #6B6E77;
  --chrome-stage: #EEF1F8;
  --color-chrome-accent: #335CBD;
  --wbc-card: rgba(255, 255, 255, 0.88);
  --wbc-fg: #1A1C21;
  --wb-paper: #EEF1F8;
  --wb-ink: #1A1C21;
  --wb-select: #335CBD;
  --ui-ink: #1A1C21;
  --ui-page-bg: #EEF1F8;
  --ui-surface-0: #EEF1F8;
  --ui-surface-1: #F6F8FC;
  --ui-surface-2: #FFFFFF;
  --ui-fill-accent: #335CBD;
  --bg: #EEF1F8;
  --surface: rgba(255, 255, 255, 0.88);
  --surface-subtle: rgba(237, 239, 245, 0.76);
  --ink: #1A1C21;
  --muted: #44474F;
  --line: rgba(215, 220, 232, 0.82);
  --accent: #335CBD;
  --accent-ink: #FFFFFF;
  --pass: #146C38;
  --pass-bg: rgba(221, 243, 228, 0.92);
  --reject: #A62922;
  --reject-bg: rgba(252, 232, 230, 0.92);
  --warn: #7A4708;
  --warn-bg: rgba(253, 236, 200, 0.92);
}
</style>`

func buildThemeBridgeScript(initialSkin string) string {
	skinJSON, _ := json.Marshal(NormalizeHostSkin(initialSkin))
	return `<script id="__agentlite_theme_bridge__">(function(){` +
		`var entries=[];` +
		`var origMM=window.matchMedia?window.matchMedia.bind(window):null;` +
		`var forcedDark=null;` +
		`function norm(s){s=String(s||"").toLowerCase();if(s==="softdark"||s==="soft-dark")return"softdark";if(s==="dark"||s==="deepink")return"dark";if(s==="glass"||s==="frosted")return"glass";if(s==="paper"||s==="light")return"paper";return"";}` +
		`function schemeKind(q){if(typeof q!=="string"||q.indexOf("prefers-color-scheme")===-1)return"";if(q.indexOf("dark")!==-1)return"dark";if(q.indexOf("light")!==-1)return"light";return"";}` +
		`if(origMM){window.matchMedia=function(q){var m=origMM(q);var kind=schemeKind(q);if(!kind)return m;var fns=[];var wrap={media:q,onchange:null,get matches(){return forcedDark===null?m.matches:(kind==="dark"?forcedDark:!forcedDark);},addEventListener:function(t,fn){if(t==="change"&&typeof fn==="function")fns.push(fn);else if(m.addEventListener)m.addEventListener(t,fn);},removeEventListener:function(t,fn){if(t==="change"){var i=fns.indexOf(fn);if(i>=0)fns.splice(i,1);}else if(m.removeEventListener)m.removeEventListener(t,fn);},addListener:function(fn){if(typeof fn==="function")fns.push(fn);},removeListener:function(fn){var i=fns.indexOf(fn);if(i>=0)fns.splice(i,1);},dispatchEvent:function(e){return m.dispatchEvent?m.dispatchEvent(e):true;}};entries.push({kind:kind,wrap:wrap,fns:fns});return wrap;};}` +
		`function notifyScheme(){for(var i=0;i<entries.length;i++){var e=entries[i];var match=(e.kind==="dark"?!!forcedDark:!forcedDark);var ev={matches:match,media:e.wrap.media};if(typeof e.wrap.onchange==="function"){try{e.wrap.onchange(ev);}catch(_){}}for(var j=0;j<e.fns.length;j++){try{e.fns[j](ev);}catch(_){}}}}` +
		`function applySkin(raw){var s=norm(raw);var root=document.documentElement;if(!s){var had=(forcedDark!==null);forcedDark=null;root.removeAttribute("data-al-skin");if(had)notifyScheme();return;}var isDark=(s==="dark"||s==="softdark");var prev=forcedDark;forcedDark=isDark;var mode=isDark?"dark":"light";root.setAttribute("data-al-skin",s);root.setAttribute("data-theme",mode);root.setAttribute("data-mode",mode);root.style.colorScheme=mode;if(prev!==isDark)notifyScheme();}` +
		`window.__AGENTLITE_SET_SKIN__=applySkin;` +
		`var qs="";try{qs=new URLSearchParams(window.location.search).get("al_skin")||"";}catch(_){}` +
		`applySkin(qs||` + string(skinJSON) + `);` +
		`})();</script>`
}

// InjectEditorHTML injects the optional LAN non-HTTPS `crypto.randomUUID` shim,
// the Agent Lite Theme 2.0 `matchMedia` / `data-theme` / `data-al-skin` early bridge,
// and the 4-skin Quiet-M3E CSS custom property sheet into an editor's `index.html`.
func InjectEditorHTML(htmlText string, skin string, needSecureShim bool) string {
	early := buildThemeBridgeScript(skin)
	if needSecureShim {
		early = secureContextShim + early
	}
	out := htmlText
	lower := strings.ToLower(out)
	if idx := strings.Index(lower, "<head"); idx >= 0 {
		if gt := strings.IndexByte(out[idx:], '>'); gt >= 0 {
			pos := idx + gt + 1
			out = out[:pos] + early + out[pos:]
		} else {
			out = early + out
		}
	} else {
		out = early + out
	}

	lower = strings.ToLower(out)
	if endHead := strings.Index(lower, "</head>"); endHead >= 0 {
		out = out[:endHead] + agentLiteStudioThemeCSS + out[endHead:]
	} else {
		out = out + agentLiteStudioThemeCSS
	}
	return out
}
