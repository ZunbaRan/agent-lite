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

// agentLiteStudioThemeCSS harmonizes the chrome of all 7 self-owned Studio editors
// (`design`, `design-system`, `slides`, `sheets`, `whiteboard`, `verify`, and `docs`)
// with Agent Lite's Quiet-M3E Theme 2.0 skins (`paper`, `softdark`, `dark`, `glass`),
// while keeping user-authored artboard/slide iframes untouched.
const agentLiteStudioThemeCSS = `<style id="__agentlite_studio_theme__">
:root {
  color-scheme: light;
  --font-sans: "Inter", -apple-system, BlinkMacSystemFont, "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", system-ui, sans-serif;
  --m3-surface: #F8F9FC;
  --m3-lowest: #FFFFFF;
  --m3-low: #F3F4F9;
  --m3-container: #EDEFF5;
  --m3-high: #E7E9F0;
  --m3-highest: #E1E3EA;
  --m3-ink: #1A1C21;
  --m3-ink-2: #44474F;
  --m3-ink-3: #6B6E77;
  --m3-outline: #DDE0E8;
  --m3-line: #E2E4EA;
  --m3-primary: #335CBD;
  --m3-on-primary: #FFFFFF;
  --m3-primary-container: #DAE2FF;
  --m3-on-primary-container: #1E3F8E;
  --m3-sec-container: #DCE2F7;
  --m3-on-sec-container: #2B3346;
  --m3-iris: #6D5A9E;
  --m3-on-iris: #FFFFFF;
  --m3-iris-container: #ECE7F8;
  --m3-on-iris-container: #3F3166;
  --m3-moss: #55612E;
  --m3-ochre: #916B23;
  --m3-teal: #2D7278;
  --m3-terracotta: #B8563A;
  --m3-rose: #9E5263;
  --m3-elev-1: 0 2px 6px -2px rgba(26,28,33,.08);
  --m3-elev-2: 0 8px 24px -8px rgba(26,28,33,.16);
  --m3-elev-3: 0 24px 48px -16px rgba(26,28,33,.24);
  --bg: var(--m3-surface);
  --surface: var(--m3-lowest);
  --surface-subtle: var(--m3-container);
  --ink: var(--m3-ink);
  --muted: var(--m3-ink-2);
  --line: var(--m3-line);
  --accent: var(--m3-primary);
  --accent-ink: var(--m3-on-primary);
  --pass: #1F6E3D;
  --pass-bg: #DDF3E4;
  --reject: #6E2B19;
  --reject-bg: #F9E6DF;
  --warn: #8C5311;
  --warn-bg: #FDECC8;
  --m3-r-pill: 18px;
  --m3-r-row: 12px;
  --al-spring: cubic-bezier(0.2, 1.5, 0.35, 1);
  --al-velvet: cubic-bezier(0.22, 1, 0.36, 1);
  --al-glide: cubic-bezier(0.22, 1.25, 0.36, 1);
  --al-snap: cubic-bezier(0.3, 1.25, 0.4, 1);
  --al-out: cubic-bezier(0.16, 1, 0.3, 1);
  --al-in: cubic-bezier(0.55, 0, 0.85, 0.25);
  --al-radix-exit: cubic-bezier(0.4, 0, 0.7, 0.2);
  --al-menu-pop: cubic-bezier(0.23, 1, 0.32, 1);
  --al-sheen-ease: cubic-bezier(0.22, 0.08, 0.25, 1);
  --al-sheen-grad: linear-gradient(90deg, rgba(255,255,255,0) 0%, rgba(255,255,255,.24) 30%, rgba(255,255,255,.72) 50%, rgba(255,255,255,.24) 70%, rgba(255,255,255,0) 100%);
}
@media (prefers-color-scheme: dark) {
  :root:not([data-al-skin]) {
    color-scheme: dark;
    --m3-surface: #222226;
    --m3-lowest: #1E1E22;
    --m3-low: #242429;
    --m3-container: #2A2A2F;
    --m3-high: #34343A;
    --m3-highest: #3C3C43;
    --m3-ink: #E2E2E7;
    --m3-ink-2: #B9B9C1;
    --m3-ink-3: #96969F;
    --m3-outline: #3A3A41;
    --m3-line: #333339;
    --m3-primary: #96B5EE;
    --m3-on-primary: #14223D;
    --m3-primary-container: rgba(150,181,238,.16);
    --m3-on-primary-container: #C6D8FA;
    --m3-sec-container: #394052;
    --m3-on-sec-container: #E2E6F5;
    --m3-iris: #C4B3F2;
    --m3-on-iris: #241942;
    --m3-iris-container: rgba(196,179,242,.18);
    --m3-on-iris-container: #E3D9FB;
    --m3-moss: #B4C87B;
    --m3-ochre: #E4BD73;
    --m3-teal: #79C7CE;
    --m3-terracotta: #F09C82;
    --m3-rose: #E89CAD;
    --m3-elev-1: 0 2px 8px -2px rgba(0,0,0,.32);
    --m3-elev-2: 0 10px 28px -8px rgba(0,0,0,.42);
    --m3-elev-3: 0 24px 48px -16px rgba(0,0,0,.55);
    --bg: var(--m3-surface);
    --surface: var(--m3-lowest);
    --surface-subtle: var(--m3-container);
    --ink: var(--m3-ink);
    --muted: var(--m3-ink-2);
    --line: var(--m3-line);
    --accent: var(--m3-primary);
    --accent-ink: var(--m3-on-primary);
    --pass: #86EBC0;
    --pass-bg: rgba(52,211,153,.16);
    --reject: #FACAC5;
    --reject-bg: rgba(242,139,130,.18);
    --warn: #FDE073;
    --warn-bg: rgba(251,191,36,.16);
    --al-sheen-grad: linear-gradient(90deg, rgba(255,255,255,0) 0%, rgba(255,255,255,.06) 32%, rgba(255,255,255,.20) 50%, rgba(255,255,255,.06) 68%, rgba(255,255,255,0) 100%);
  }
}

/* 1. 纸面 (Quiet M3E Bright - paper) */
html:root[data-al-skin="paper"],
html:root[data-theme][data-al-skin="paper"],
html:root[data-mode][data-al-skin="paper"] {
  color-scheme: light;
  --m3-surface: #F8F9FC;
  --m3-lowest: #FFFFFF;
  --m3-low: #F3F4F9;
  --m3-container: #EDEFF5;
  --m3-high: #E7E9F0;
  --m3-highest: #E1E3EA;
  --m3-ink: #1A1C21;
  --m3-ink-2: #44474F;
  --m3-ink-3: #6B6E77;
  --m3-outline: #DDE0E8;
  --m3-line: #E2E4EA;
  --m3-primary: #335CBD;
  --m3-on-primary: #FFFFFF;
  --m3-primary-container: #DAE2FF;
  --m3-on-primary-container: #1E3F8E;
  --m3-sec-container: #DCE2F7;
  --m3-on-sec-container: #2B3346;
  --m3-iris: #6D5A9E;
  --m3-on-iris: #FFFFFF;
  --m3-iris-container: #ECE7F8;
  --m3-on-iris-container: #3F3166;
  --m3-moss: #55612E;
  --m3-ochre: #916B23;
  --m3-teal: #2D7278;
  --m3-terracotta: #B8563A;
  --m3-rose: #9E5263;
  --m3-elev-1: 0 2px 6px -2px rgba(26,28,33,.08);
  --m3-elev-2: 0 8px 24px -8px rgba(26,28,33,.16);
  --m3-elev-3: 0 24px 48px -16px rgba(26,28,33,.24);
  --bg: var(--m3-surface);
  --surface: var(--m3-lowest);
  --surface-subtle: var(--m3-container);
  --ink: var(--m3-ink);
  --muted: var(--m3-ink-2);
  --line: var(--m3-line);
  --accent: var(--m3-primary);
  --accent-ink: var(--m3-on-primary);
  --pass: #1F6E3D;
  --pass-bg: #DDF3E4;
  --reject: #6E2B19;
  --reject-bg: #F9E6DF;
  --warn: #8C5311;
  --warn-bg: #FDECC8;
  --al-sheen-grad: linear-gradient(90deg, rgba(255,255,255,0) 0%, rgba(255,255,255,.24) 30%, rgba(255,255,255,.72) 50%, rgba(255,255,255,.24) 70%, rgba(255,255,255,0) 100%);
}

/* 2. 柔暗 (Alma-calibrated Cool Blue-Slate Soft Dark - softdark) */
html:root[data-al-skin="softdark"],
html:root[data-theme][data-al-skin="softdark"],
html:root[data-mode][data-al-skin="softdark"] {
  color-scheme: dark;
  --m3-surface: #222226;
  --m3-lowest: #1E1E22;
  --m3-low: #242429;
  --m3-container: #2A2A2F;
  --m3-high: #34343A;
  --m3-highest: #3C3C43;
  --m3-ink: #E2E2E7;
  --m3-ink-2: #B9B9C1;
  --m3-ink-3: #96969F;
  --m3-outline: #3A3A41;
  --m3-line: #333339;
  --m3-primary: #96B5EE;
  --m3-on-primary: #14223D;
  --m3-primary-container: rgba(150,181,238,.16);
  --m3-on-primary-container: #C6D8FA;
  --m3-sec-container: #394052;
  --m3-on-sec-container: #E2E6F5;
  --m3-iris: #C4B3F2;
  --m3-on-iris: #241942;
  --m3-iris-container: rgba(196,179,242,.18);
  --m3-on-iris-container: #E3D9FB;
  --m3-moss: #B4C87B;
  --m3-ochre: #E4BD73;
  --m3-teal: #79C7CE;
  --m3-terracotta: #F09C82;
  --m3-rose: #E89CAD;
  --m3-elev-1: 0 2px 8px -2px rgba(0,0,0,.32);
  --m3-elev-2: 0 10px 28px -8px rgba(0,0,0,.42);
  --m3-elev-3: 0 24px 48px -16px rgba(0,0,0,.55);
  --bg: var(--m3-surface);
  --surface: var(--m3-lowest);
  --surface-subtle: var(--m3-container);
  --ink: var(--m3-ink);
  --muted: var(--m3-ink-2);
  --line: var(--m3-line);
  --accent: var(--m3-primary);
  --accent-ink: var(--m3-on-primary);
  --pass: #86EBC0;
  --pass-bg: rgba(52,211,153,.16);
  --reject: #FACAC5;
  --reject-bg: rgba(242,139,130,.18);
  --warn: #FDE073;
  --warn-bg: rgba(251,191,36,.16);
  --al-sheen-grad: linear-gradient(90deg, rgba(255,255,255,0) 0%, rgba(255,255,255,.06) 32%, rgba(255,255,255,.20) 50%, rgba(255,255,255,.06) 68%, rgba(255,255,255,0) 100%);
}

/* 3. 深墨 (Dark Ink - dark) */
html:root[data-al-skin="dark"],
html:root[data-theme][data-al-skin="dark"],
html:root[data-mode][data-al-skin="dark"] {
  color-scheme: dark;
  --m3-surface: #1B1C22;
  --m3-lowest: #15161B;
  --m3-low: #1F2027;
  --m3-container: #252730;
  --m3-high: #2E313D;
  --m3-highest: #363946;
  --m3-ink: #F2F3F7;
  --m3-ink-2: #A6ACBC;
  --m3-ink-3: #788092;
  --m3-outline: #3F4350;
  --m3-line: rgba(255,255,255,.085);
  --m3-primary: #8FAEE6;
  --m3-on-primary: #14223D;
  --m3-primary-container: rgba(143,174,230,.16);
  --m3-on-primary-container: #C6D8FA;
  --m3-sec-container: #3A4358;
  --m3-on-sec-container: #DCE2F7;
  --m3-iris: #C4B3F2;
  --m3-on-iris: #241942;
  --m3-iris-container: rgba(196,179,242,.18);
  --m3-on-iris-container: #E0D5FA;
  --m3-moss: #B4C87B;
  --m3-ochre: #E4BD73;
  --m3-teal: #79C7CE;
  --m3-terracotta: #F09C82;
  --m3-rose: #E89CAD;
  --m3-elev-1: 0 2px 8px -2px rgba(0,0,0,.35);
  --m3-elev-2: 0 10px 28px -8px rgba(0,0,0,.45);
  --m3-elev-3: 0 24px 48px -16px rgba(0,0,0,.60);
  --bg: var(--m3-surface);
  --surface: var(--m3-lowest);
  --surface-subtle: var(--m3-container);
  --ink: var(--m3-ink);
  --muted: var(--m3-ink-2);
  --line: var(--m3-line);
  --accent: var(--m3-primary);
  --accent-ink: var(--m3-on-primary);
  --pass: #7EE7B8;
  --pass-bg: rgba(52,211,153,.16);
  --reject: #FAD0C3;
  --reject-bg: rgba(240,156,130,.18);
  --warn: #FCD34D;
  --warn-bg: rgba(251,191,36,.16);
  --al-sheen-grad: linear-gradient(90deg, rgba(255,255,255,0) 0%, rgba(255,255,255,.06) 32%, rgba(255,255,255,.20) 50%, rgba(255,255,255,.06) 68%, rgba(255,255,255,0) 100%);
}

/* 4. 磨砂 (Frosted Glass - glass) */
html:root[data-al-skin="glass"],
html:root[data-theme][data-al-skin="glass"],
html:root[data-mode][data-al-skin="glass"] {
  color-scheme: light;
  --m3-surface: #EEF1F8;
  --m3-lowest: rgba(255,255,255,.90);
  --m3-low: rgba(243,244,249,.76);
  --m3-container: rgba(237,239,245,.78);
  --m3-high: rgba(231,233,240,.88);
  --m3-highest: rgba(225,227,234,.90);
  --m3-ink: #1A1C21;
  --m3-ink-2: #44474F;
  --m3-ink-3: #6B6E77;
  --m3-outline: rgba(221,224,232,.88);
  --m3-line: rgba(226,228,234,.85);
  --m3-primary: #335CBD;
  --m3-on-primary: #FFFFFF;
  --m3-primary-container: rgba(218,226,255,.90);
  --m3-on-primary-container: #1E3F8E;
  --m3-sec-container: rgba(220,226,247,.92);
  --m3-on-sec-container: #2B3346;
  --m3-iris: #6D5A9E;
  --m3-on-iris: #FFFFFF;
  --m3-iris-container: rgba(236,231,248,.92);
  --m3-on-iris-container: #3F3166;
  --m3-moss: #55612E;
  --m3-ochre: #916B23;
  --m3-teal: #2D7278;
  --m3-terracotta: #B8563A;
  --m3-rose: #9E5263;
  --m3-elev-1: 0 2px 6px -2px rgba(26,28,33,.08);
  --m3-elev-2: 0 8px 24px -8px rgba(26,28,33,.16);
  --m3-elev-3: 0 24px 48px -16px rgba(26,28,33,.24);
  --bg: var(--m3-surface);
  --surface: var(--m3-lowest);
  --surface-subtle: var(--m3-container);
  --ink: var(--m3-ink);
  --muted: var(--m3-ink-2);
  --line: var(--m3-line);
  --accent: var(--m3-primary);
  --accent-ink: var(--m3-on-primary);
  --pass: #1F6E3D;
  --pass-bg: rgba(221,243,228,.90);
  --reject: #6E2B19;
  --reject-bg: rgba(249,230,223,.90);
  --warn: #8C5311;
  --warn-bg: rgba(253,236,200,.90);
  --al-sheen-grad: linear-gradient(90deg, rgba(255,255,255,0) 0%, rgba(255,255,255,.24) 30%, rgba(255,255,255,.72) 50%, rgba(255,255,255,.24) 70%, rgba(255,255,255,0) 100%);
}

/* M3E Typography Weight Ceiling (400 / 500 / 600 only — never 700+) */
b, strong { font-weight: 600; }

/* Non-blocking LAN Collab HUD placement */
#__al_collab_hud__ { left: 236px !important; bottom: 54px !important; pointer-events: none !important; }
#__al_collab_hud__ .__al_hud_pill, #__al_collab_hud__ .__al_hud_feed { pointer-events: auto !important; }

/* Shared Quiet-M3E + Adaptive Look Utility Classes */
.m3-seed-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--m3-seed, var(--m3-iris));
  flex-shrink: 0;
  display: inline-block;
}
.m3-btn-primary,
.m3-btn-tonal,
.m3-btn-quiet,
.m3-btn-ghost {
  border-radius: var(--m3-r-pill, 18px);
  font-family: var(--font-sans);
  font-size: 12px;
  font-weight: 500;
  line-height: 1.35;
  padding: 6px 14px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  cursor: pointer;
  white-space: nowrap;
  word-break: keep-all;
  flex-shrink: 0;
  box-shadow: none;
  transition: transform 220ms var(--al-spring), background-color .14s ease, color .14s ease, border-color .14s ease;
}
.m3-btn-primary {
  border: none;
  background: var(--m3-primary);
  color: var(--m3-on-primary);
}
.m3-btn-primary:hover:not(:disabled) { filter: brightness(0.95); }
.m3-btn-tonal {
  border: none;
  background: var(--m3-sec-container);
  color: var(--m3-on-sec-container);
}
.m3-btn-tonal:hover:not(:disabled) { background: var(--m3-high); }
.m3-btn-quiet {
  border: 1px solid var(--m3-outline);
  background: transparent;
  color: var(--m3-ink-2);
  padding: 5px 13px;
}
.m3-btn-quiet:hover:not(:disabled) { background: var(--m3-high); color: var(--m3-ink); }
.m3-btn-ghost {
  border: none;
  background: transparent;
  color: var(--m3-primary);
  padding: 5px 11px;
}
.m3-btn-ghost:hover:not(:disabled) { background: var(--m3-high); }
.m3-btn-primary:disabled,
.m3-btn-tonal:disabled,
.m3-btn-quiet:disabled,
.m3-btn-ghost:disabled {
  opacity: 0.38;
  cursor: not-allowed;
}
.m3-seg {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 3px;
  border-radius: var(--m3-r-pill, 18px);
  background: var(--m3-container);
  border: none;
  box-shadow: none;
}
.m3-seg > button {
  border: none;
  border-radius: 15px;
  background: transparent;
  color: var(--m3-ink-2);
  padding: 4px 11px;
  font-family: var(--font-sans);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  word-break: keep-all;
  flex-shrink: 0;
  box-shadow: none;
}
.m3-seg > button:hover:not(.active) { background: var(--m3-high); color: var(--m3-ink); }
.m3-seg > button.active {
  background: var(--m3-sec-container);
  color: var(--m3-on-sec-container);
  font-weight: 600;
}
.m3-metric-strip {
  display: grid;
  grid-auto-flow: column;
  grid-auto-columns: 1fr;
  background: var(--m3-low);
  border-radius: 16px;
  border: none;
  box-shadow: none;
  padding: 12px 0;
}
.m3-metric-strip > * {
  padding: 2px 16px;
  min-width: 0;
}
.m3-metric-strip > * + * {
  border-left: 1px solid var(--m3-line);
}

/* ==================== ALMA MOTION & VISUAL CRAFT ENGINE ==================== */
* { scrollbar-width: thin; scrollbar-color: rgba(120,126,142,.28) transparent; }
::-webkit-scrollbar { width: 5px; height: 5px; }
::-webkit-scrollbar-track { background: transparent; }
::-webkit-scrollbar-thumb { background: rgba(120,126,142,.28); border-radius: 999px; }
::-webkit-scrollbar-thumb:hover { background: rgba(120,126,142,.48); }

/* B. Alma FLIP Sliding Segmented Pill & Underline Tab Glider */
[data-al-seg-ready="1"] { position: relative; isolation: isolate; }
[data-al-seg-ready="1"] > button,
[data-al-seg-ready="1"] > [role="tab"] { position: relative; z-index: 1; }
[data-al-seg-live="1"] > button.active,
[data-al-seg-live="1"] > [role="tab"].active { background: transparent !important; box-shadow: none !important; }
.__al_seg_glider {
  position: absolute;
  top: 0;
  left: 0;
  z-index: 0;
  pointer-events: none;
  background: var(--m3-sec-container);
  border-radius: 15px;
  transform-origin: 0 50%;
  will-change: transform;
}
[data-al-tabs-ready="1"] { position: relative; }
[data-al-tabs-live="1"] > button.active,
[data-al-tabs-live="1"] > [role="tab"].active { border-bottom-color: transparent !important; }
.__al_tab_glider {
  position: absolute;
  left: 0;
  bottom: 0;
  height: 2px;
  border-radius: 2px;
  background: var(--m3-primary);
  pointer-events: none;
  transform-origin: 0 50%;
  will-change: transform;
}

/* C. Alma One-Shot 20deg Specular Sheen Sweep */
.__al_sheen_clip {
  position: absolute;
  inset: 0;
  border-radius: inherit;
  overflow: hidden;
  pointer-events: none;
  z-index: 3;
}
.__al_sheen_bar,
.al-sheen-once::after {
  content: "";
  position: absolute;
  top: -20px;
  bottom: -20px;
  left: 0;
  width: 44%;
  pointer-events: none;
  background: var(--al-sheen-grad);
  transform: translate3d(-120%, 0, 0) skewX(-20deg);
  animation: __al_sheen_sweep 760ms var(--al-sheen-ease) 1 forwards;
}
.al-sheen-once { position: relative; overflow: hidden; }
@keyframes __al_sheen_sweep {
  0% { transform: translate3d(-120%, 0, 0) skewX(-20deg); opacity: 0; }
  14% { opacity: 1; }
  84% { opacity: 1; }
  100% { transform: translate3d(260%, 0, 0) skewX(-20deg); opacity: 0; }
}

/* D. Alma BlurSettle Content Swap */
.al-blur-settle {
  animation: __al_blur_settle 190ms var(--al-out) 1;
}
@keyframes __al_blur_settle {
  0% { opacity: 0.76; filter: blur(2.2px); transform: translateY(3px); }
  100% { opacity: 1; filter: blur(0); transform: none; }
}

/* E. Alma Character-Level Text-Run Shimmer (idle-paused) */
.al-text-shimmer:not(button):not(.btn):not([class*="m3-btn-"]),
[data-al-busy="true"]:not(button):not(.btn):not([class*="m3-btn-"]),
.is-busy:not(button):not(.btn):not([class*="m3-btn-"]) {
  background-image: linear-gradient(112deg, var(--m3-ink-3) 0%, var(--m3-ink-3) 34%, var(--m3-iris) 47%, var(--m3-primary) 53%, var(--m3-ink-3) 66%, var(--m3-ink-3) 100%);
  background-size: 240% 100%;
  -webkit-background-clip: text;
  background-clip: text;
  -webkit-text-fill-color: transparent;
  color: transparent;
  animation: __al_text_shimmer 1.65s linear infinite;
}
:is(button, .btn, [class*="m3-btn-"]):is(.al-text-shimmer, [data-al-busy="true"], .is-busy) {
  position: relative;
  overflow: hidden;
}
:is(button, .btn, [class*="m3-btn-"]):is(.al-text-shimmer, [data-al-busy="true"], .is-busy)::after {
  content: "";
  position: absolute;
  top: -16px;
  bottom: -16px;
  left: 0;
  width: 46%;
  pointer-events: none;
  background: var(--al-sheen-grad);
  animation: __al_sheen_sweep 1.35s linear infinite;
}
[data-al-busy="false"],
html[data-al-hidden="1"] .al-text-shimmer,
html[data-al-hidden="1"] [data-al-busy="true"],
html[data-al-hidden="1"] .is-busy,
html[data-al-hidden="1"] :is(button, .btn, [class*="m3-btn-"]):is(.al-text-shimmer, [data-al-busy="true"], .is-busy)::after {
  animation: none !important;
}
@keyframes __al_text_shimmer {
  0% { background-position: 100% 50%; }
  100% { background-position: -100% 50%; }
}

/* F. Composer Focus Sweep, Tactile Press, Radix Popover, 14ms Row Stagger, Scroll Fades & Toast */
:where(textarea) {
  transition: border-color 180ms var(--al-out), box-shadow 220ms var(--al-out);
}
:where(textarea:focus, textarea:focus-visible) {
  border-color: var(--m3-primary);
  box-shadow: 0 0 0 1.5px var(--m3-primary-container), var(--m3-elev-1);
}
textarea.__al_comp_sweep {
  background-image: var(--al-sheen-grad);
  background-size: 46% 100%;
  background-repeat: no-repeat;
  animation: __al_comp_focus_sweep 680ms var(--al-sheen-ease) 1;
}
@keyframes __al_comp_focus_sweep {
  0% { background-position: -60% 0; }
  100% { background-position: 160% 0; }
}
:where(.btn, [class*="m3-btn-"], header button, .toolbar button, .drawer button, aside button, .right-rail button, .left-rail button, .modal-card button, .dropdown-menu button):not(:disabled):not([role="tab"]) {
  transition: transform 220ms var(--al-spring), background-color 140ms ease, color 140ms ease, border-color 140ms ease, opacity 140ms ease;
}
:where(.btn, [class*="m3-btn-"], header button, .toolbar button, .drawer button, aside button, .right-rail button, .left-rail button, .modal-card button, .dropdown-menu button):not(:disabled):not([role="tab"]):active {
  transform: scale(0.97);
  transition-duration: 75ms;
  transition-timing-function: var(--al-out);
}
.dropdown-menu.open,
.popover.open,
[data-al-popover].open,
.al-popover-enter {
  transform-origin: top right;
  animation: __al_radix_pop 240ms var(--al-out) backwards;
}
.dropdown-menu.align-left.open { transform-origin: top left; }
.modal-backdrop.open { animation: __al_backdrop_in 180ms ease-out backwards; }
.modal-backdrop.open > .modal-card,
dialog[open] {
  transform-origin: center center;
  animation: __al_radix_pop 240ms var(--al-out) backwards;
}
@keyframes __al_radix_pop {
  0% { opacity: 0; transform: translateY(-4px) scale(0.95); }
  100% { opacity: 1; transform: none; }
}
@keyframes __al_backdrop_in {
  0% { opacity: 0; }
  100% { opacity: 1; }
}
.__al_row_stagger {
  animation: __al_row_unfold 210ms var(--al-velvet) backwards;
  animation-delay: calc(var(--al-row-i, 0) * 14ms);
}
@keyframes __al_row_unfold {
  0% { opacity: 0; transform: translateY(-5px); }
  100% { opacity: 1; transform: none; }
}
.al-scroll-fade[data-al-fade="bottom"] {
  -webkit-mask-image: linear-gradient(to bottom, #000 0, #000 calc(100% - 16px), transparent 100%);
  mask-image: linear-gradient(to bottom, #000 0, #000 calc(100% - 16px), transparent 100%);
}
.al-scroll-fade[data-al-fade="top"] {
  -webkit-mask-image: linear-gradient(to bottom, transparent 0, #000 16px, #000 100%);
  mask-image: linear-gradient(to bottom, transparent 0, #000 16px, #000 100%);
}
.al-scroll-fade[data-al-fade="both"] {
  -webkit-mask-image: linear-gradient(to bottom, transparent 0, #000 16px, #000 calc(100% - 16px), transparent 100%);
  mask-image: linear-gradient(to bottom, transparent 0, #000 16px, #000 calc(100% - 16px), transparent 100%);
}
.al-scroll-fade[data-al-fade="none"] {
  -webkit-mask-image: none;
  mask-image: none;
}
.toast {
  border-radius: var(--m3-r-row, 12px);
  max-width: min(440px, calc(100vw - 32px));
  transition: opacity 180ms var(--al-out), transform 280ms var(--al-spring) !important;
}
.toast.show {
  pointer-events: auto !important;
  cursor: pointer;
}
@media (prefers-reduced-motion: reduce) {
  *, *::before, *::after {
    animation-duration: 0.01ms !important;
    animation-iteration-count: 1 !important;
    transition-duration: 0.01ms !important;
    scroll-behavior: auto !important;
  }
  .al-blur-settle,
  .__al_sheen_bar,
  .al-sheen-once::after,
  .__al_row_stagger,
  textarea.__al_comp_sweep,
  .dropdown-menu.open,
  .modal-backdrop.open,
  .modal-backdrop.open > .modal-card {
    animation: none !important;
    filter: none !important;
  }
  .al-text-shimmer:not(button):not(.btn):not([class*="m3-btn-"]),
  [data-al-busy="true"]:not(button):not(.btn):not([class*="m3-btn-"]),
  .is-busy:not(button):not(.btn):not([class*="m3-btn-"]) {
    animation: none !important;
    background-image: none !important;
    -webkit-text-fill-color: currentColor !important;
    color: var(--m3-ink-2) !important;
  }
  :is(button, .btn, [class*="m3-btn-"]):is(.al-text-shimmer, [data-al-busy="true"], .is-busy)::after {
    animation: none !important;
    display: none !important;
  }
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

const studioMotionScript = `<script id="__agentlite_motion_craft__">(function(){` +
	`'use strict';` +
	`if(window.AgentLiteMotion&&window.AgentLiteMotion.__v===1)return;` +
	`var pingBook=new Set();` +
	`var trackMap=new WeakMap();` +
	`var primedContainers=new WeakSet();` +
	`var bootAt=performance.now();` +
	`var userActed=false;` +
	`var seq=0;` +
	`var SEG_SEL='.seg,.m3-seg,.mode-seg,#mode-seg,[data-al-seg]';` +
	`var TAB_SEL='.drawer-tabs,.tabs-row,.filter-tabs,.rail-tabs,[data-al-tabs]';` +
	`var SCROLL_SEL='.al-scroll-fade,.threads-scroll,.rail-list,.drawer-body,.board-list';` +
	`var ROW_SEL='[data-thread-id]:not(button):not(input):not(textarea),[data-comment-id]:not(button),[data-sug-id]:not(button),.thread-card,.comment-card,.sug-card,.suggestion-card';` +
	`function reducedMotion(){try{return!!(window.matchMedia&&window.matchMedia('(prefers-reduced-motion: reduce)').matches);}catch(_){return false;}}` +
	`function recordPing(key){if(pingBook.has(key))return false;if(pingBook.size>4096){var first=pingBook.values().next().value;pingBook.delete(first);}pingBook.add(key);return true;}` +
	`function sheenOnce(el,id){` +
	`if(!el||el.nodeType!==1)return false;` +
	`if(id!==undefined&&id!==null&&id!==''){if(!recordPing(String(id)))return false;}` +
	`el.__alLastSheen=performance.now();` +
	`if(reducedMotion())return true;` +
	`var tag=el.tagName;` +
	`if(tag==='TEXTAREA'){el.classList.remove('__al_comp_sweep');void el.offsetWidth;el.classList.add('__al_comp_sweep');setTimeout(function(){el.classList.remove('__al_comp_sweep');},720);return true;}` +
	`if(tag==='INPUT'||tag==='IMG'||tag==='BR'||tag==='HR')return true;` +
	`try{if(getComputedStyle(el).position==='static')el.style.position='relative';}catch(_){}` +
	`var old=el.querySelector(':scope > .__al_sheen_clip');if(old)old.remove();` +
	`var clip=document.createElement('span');clip.className='__al_sheen_clip';clip.setAttribute('aria-hidden','true');` +
	`var bar=document.createElement('span');bar.className='__al_sheen_bar';clip.appendChild(bar);el.appendChild(clip);` +
	`var done=false;function clean(){if(done)return;done=true;if(clip.parentNode)clip.remove();}` +
	`bar.addEventListener('animationend',clean,{once:true});setTimeout(clean,820);` +
	`return true;` +
	`}` +
	`function blurSettle(el){` +
	`if(!el||el.nodeType!==1||reducedMotion())return false;` +
	`if(el.__alBlurTimer)clearTimeout(el.__alBlurTimer);` +
	`el.classList.remove('al-blur-settle');void el.offsetWidth;el.classList.add('al-blur-settle');` +
	`function clean(){if(el.__alBlurTimer){clearTimeout(el.__alBlurTimer);el.__alBlurTimer=0;}el.classList.remove('al-blur-settle');if(el.style.filter)el.style.filter='';}` +
	`el.addEventListener('animationend',clean,{once:true});` +
	`el.__alBlurTimer=setTimeout(clean,230);` +
	`return true;` +
	`}` +
	`function staggerRows(container,itemSel){` +
	`if(!container||container.nodeType!==1||reducedMotion())return false;` +
	`var kids=itemSel?container.querySelectorAll(itemSel):container.children;` +
	`if(!kids||!kids.length)return false;` +
	`var n=Math.min(kids.length,16);` +
	`for(var i=0;i<n;i++){` +
	`var row=kids[i];if(!row||row.nodeType!==1||row.classList.contains('__al_seg_glider')||row.classList.contains('__al_tab_glider'))continue;` +
	`row.style.setProperty('--al-row-i',String(Math.min(i,10)));` +
	`row.classList.remove('__al_row_stagger');void row.offsetWidth;row.classList.add('__al_row_stagger');` +
	`(function(r){setTimeout(function(){r.classList.remove('__al_row_stagger');r.style.removeProperty('--al-row-i');},380);})(row);` +
	`}` +
	`return true;` +
	`}` +
	`function activeChildOf(track){` +
	`var kids=track.children;for(var i=0;i<kids.length;i++){var c=kids[i];if((c.tagName==='BUTTON'||c.getAttribute('role')==='tab')&&(c.classList.contains('active')||c.getAttribute('aria-selected')==='true'))return c;}` +
	`return null;` +
	`}` +
	`function measureBtn(btn){return{left:btn.offsetLeft,top:btn.offsetTop,width:btn.offsetWidth,height:btn.offsetHeight};}` +
	`function ensureGlider(track,isTabs){` +
	`var cls=isTabs?'__al_tab_glider':'__al_seg_glider';` +
	`var g=track.querySelector(':scope > .'+cls);` +
	`if(!g){g=document.createElement('span');g.className=cls;g.setAttribute('aria-hidden','true');track.appendChild(g);}` +
	`track.setAttribute(isTabs?'data-al-tabs-ready':'data-al-seg-ready','1');` +
	`return g;` +
	`}` +
	`function snapshotTrack(track){` +
	`if(!track||track.nodeType!==1)return;` +
	`var isTabs=track.matches&&track.matches(TAB_SEL);` +
	`var cls=isTabs?'__al_tab_glider':'__al_seg_glider';` +
	`var g=track.querySelector(':scope > .'+cls);` +
	`var st=trackMap.get(track)||{};` +
	`if(g&&st.animUntil&&performance.now()<st.animUntil){` +
	`var gr=g.getBoundingClientRect(),tr=track.getBoundingClientRect();` +
	`if(gr.width>0){st.rect={left:gr.left-tr.left,top:gr.top-tr.top,width:gr.width,height:gr.height};trackMap.set(track,st);return;}` +
	`}` +
	`var btn=activeChildOf(track);if(!btn||btn.offsetWidth<=0)return;` +
	`st.rect=measureBtn(btn);st.btn=btn;trackMap.set(track,st);` +
	`}` +
	`function syncTrack(track,isTabs,animate,force){` +
	`if(!track||track.nodeType!==1)return;` +
	`var liveAttr=isTabs?'data-al-tabs-live':'data-al-seg-live';` +
	`var btn=activeChildOf(track);` +
	`var g=ensureGlider(track,isTabs);` +
	`if(!btn||btn.offsetWidth<=0){track.removeAttribute(liveAttr);g.style.opacity='0';return;}` +
	`var next=measureBtn(btn);` +
	`var st=trackMap.get(track)||{};` +
	`var prev=st.rect;` +
	`var same=prev&&Math.abs(prev.left-next.left)<0.5&&Math.abs(prev.width-next.width)<0.5&&(isTabs||Math.abs(prev.top-next.top)<0.5);` +
	`if(!force&&same&&g.parentNode===track&&track.getAttribute(liveAttr)==='1')return;` +
	`track.setAttribute(liveAttr,'1');` +
	`g.style.opacity='1';` +
	`g.style.transition='none';` +
	`g.style.left=next.left+'px';` +
	`g.style.width=next.width+'px';` +
	`if(!isTabs){g.style.top=next.top+'px';g.style.height=next.height+'px';}` +
	`if(animate&&!reducedMotion()&&prev&&prev.width>0&&!same){` +
	`var dx=prev.left-next.left;` +
	`var dy=isTabs?0:(prev.top-next.top);` +
	`var sx=prev.width/Math.max(1,next.width);` +
	`g.style.transform='translate3d('+dx.toFixed(2)+'px,'+dy.toFixed(2)+'px,0) scaleX('+sx.toFixed(4)+')';` +
	`void g.offsetWidth;` +
	`g.style.transition='transform 240ms var(--al-velvet)';` +
	`g.style.transform='translate3d(0,0,0) scaleX(1)';` +
	`st.animUntil=performance.now()+250;` +
	`}else{` +
	`g.style.transform='translate3d(0,0,0) scaleX(1)';` +
	`st.animUntil=0;` +
	`}` +
	`st.rect=next;st.btn=btn;trackMap.set(track,st);` +
	`}` +
	`function syncFlip(root,animate,force){` +
	`var scope=(root&&root.querySelectorAll)?root:document;` +
	`var segs=scope.querySelectorAll(SEG_SEL);for(var i=0;i<segs.length;i++)syncTrack(segs[i],false,!!animate,!!force);` +
	`var tabs=scope.querySelectorAll(TAB_SEL);for(var j=0;j<tabs.length;j++)syncTrack(tabs[j],true,!!animate,!!force);` +
	`}` +
	`function updateScrollFade(el){` +
	`if(!el||el.nodeType!==1)return'none';` +
	`if(!el.classList.contains('al-scroll-fade'))el.classList.add('al-scroll-fade');` +
	`var max=el.scrollHeight-el.clientHeight;` +
	`var state='none';` +
	`if(max>3){var st=el.scrollTop;var top=st>3;var bot=st<max-3;state=(top&&bot)?'both':(top?'top':(bot?'bottom':'none'));}` +
	`if(el.getAttribute('data-al-fade')!==state)el.setAttribute('data-al-fade',state);` +
	`return state;` +
	`}` +
	`function syncAllScrollFades(){` +
	`var list=document.querySelectorAll(SCROLL_SEL);` +
	`for(var i=0;i<list.length;i++)updateScrollFade(list[i]);` +
	`}` +
	`function rowKeyOf(el){` +
	`var d=el.dataset||{};` +
	`var id=d.threadId||d.commentId||d.sugId||el.id||'';` +
	`if(id)return'row:'+id;` +
	`var txt=(el.textContent||'').trim().slice(0,48);` +
	`return txt?('rowtxt:'+txt):'';` +
	`}` +
	`function scanCommentRows(primeOnly){` +
	`var rows=document.querySelectorAll(ROW_SEL);` +
	`var early=primeOnly||(!userActed&&(performance.now()-bootAt<900));` +
	`for(var i=0;i<rows.length;i++){` +
	`var r=rows[i];var k=rowKeyOf(r);if(!k)continue;` +
	`var par=r.parentElement;` +
	`if(early||(par&&!primedContainers.has(par)&&!userActed)){recordPing(k);}else if(!pingBook.has(k)){sheenOnce(r,k);}` +
	`}` +
	`for(var j=0;j<rows.length;j++){if(rows[j].parentElement)primedContainers.add(rows[j].parentElement);}` +
	`}` +
	`var boundToasts=new WeakSet();` +
	`function bindToasts(){` +
	`var toasts=document.querySelectorAll('.toast');` +
	`for(var i=0;i<toasts.length;i++){` +
	`var t=toasts[i];if(boundToasts.has(t))continue;boundToasts.add(t);` +
	`(function(toast){` +
	`var sx=0,sy=0;` +
	`toast.addEventListener('pointerenter',function(){toast.dataset.alHover='1';if(toast.__alLeaveT){clearTimeout(toast.__alLeaveT);toast.__alLeaveT=0;}});` +
	`toast.addEventListener('pointerleave',function(){toast.dataset.alHover='';if(toast.dataset.alHold==='1'){toast.dataset.alHold='';toast.__alLeaveT=setTimeout(function(){toast.classList.remove('show');},950);}});` +
	`toast.addEventListener('pointerdown',function(e){sx=e.clientX;sy=e.clientY;});` +
	`toast.addEventListener('pointerup',function(e){if(Math.abs(e.clientX-sx)>26||(e.clientY-sy)>22){toast.dataset.alHover='';toast.dataset.alHold='';toast.classList.remove('show');}});` +
	`toast.addEventListener('click',function(){toast.dataset.alHover='';toast.dataset.alHold='';toast.classList.remove('show');});` +
	`})(t);` +
	`}` +
	`}` +
	`function isCtaBtn(btn){` +
	`if(!btn||btn.disabled)return false;` +
	`var cl=btn.classList;` +
	`if(cl.contains('m3-btn-primary')||cl.contains('btn-primary')||cl.contains('primary')||cl.contains('btn-iris')||cl.contains('iris-tonal'))return true;` +
	`var tx=(btn.textContent||'').trim();` +
	`return tx.indexOf('发给 Agent')!==-1||tx.indexOf('通过验收')!==-1||tx.indexOf('导出')!==-1||tx==='接受'||tx.indexOf('接受 ')===0;` +
	`}` +
	`function mountObservers(){` +
	`document.addEventListener('pointerdown',function(e){` +
	`userActed=true;` +
	`var t=e.target&&e.target.closest?e.target.closest(SEG_SEL+','+TAB_SEL):null;` +
	`if(t)snapshotTrack(t);` +
	`},{capture:true,passive:true});` +
	`document.addEventListener('click',function(e){` +
	`userActed=true;` +
	`if(!e.target||!e.target.closest)return;` +
	`var seg=e.target.closest(SEG_SEL);` +
	`var tab=seg?null:e.target.closest(TAB_SEL);` +
	`if(seg||tab){var tr=seg||tab;var isT=!!tab;requestAnimationFrame(function(){syncTrack(tr,isT,true,false);});}` +
	`var btn=e.target.closest('button');` +
	`if(btn&&isCtaBtn(btn)){var now=performance.now();if(!btn.__alLastSheen||now-btn.__alLastSheen>240){sheenOnce(btn,'cta:'+(++seq)+':'+Math.round(now));}}` +
	`},false);` +
	`document.addEventListener('focusin',function(e){` +
	`var ta=e.target;` +
	`if(ta&&ta.tagName==='TEXTAREA'&&!reducedMotion()){` +
	`var now=performance.now();if(!ta.__alFocusAt||now-ta.__alFocusAt>450){ta.__alFocusAt=now;ta.classList.remove('__al_comp_sweep');void ta.offsetWidth;ta.classList.add('__al_comp_sweep');setTimeout(function(){ta.classList.remove('__al_comp_sweep');},720);}` +
	`}` +
	`},true);` +
	`document.addEventListener('scroll',function(e){` +
	`var el=e.target;` +
	`if(el&&el.nodeType===1&&(el.classList.contains('al-scroll-fade')||(el.matches&&el.matches(SCROLL_SEL))))updateScrollFade(el);` +
	`},{capture:true,passive:true});` +
	`document.addEventListener('visibilitychange',function(){` +
	`if(document.hidden)document.documentElement.setAttribute('data-al-hidden','1');` +
	`else document.documentElement.removeAttribute('data-al-hidden');` +
	`});` +
	`window.addEventListener('resize',function(){syncFlip(document,false,true);syncAllScrollFades();},{passive:true});` +
	`var rafPending=false;` +
	`var dirtySeg=new Set(),dirtyTab=new Set();` +
	`var obs=new MutationObserver(function(muts){` +
	`for(var i=0;i<muts.length;i++){` +
	`var m=muts[i];var tg=m.target;` +
	`if(m.type==='attributes'&&tg&&tg.nodeType===1&&tg.classList.contains('toast')){` +
	`if(!tg.classList.contains('show')&&tg.dataset.alHover==='1'){tg.dataset.alHold='1';tg.classList.add('show');}` +
	`continue;` +
	`}` +
	`if(m.type==='attributes'&&tg&&tg.nodeType===1&&(tg.tagName==='BUTTON'||tg.getAttribute('role')==='tab')){` +
	`var p=tg.parentElement;` +
	`if(p&&p.matches){if(p.matches(SEG_SEL))dirtySeg.add(p);else if(p.matches(TAB_SEL))dirtyTab.add(p);}` +
	`}` +
	`}` +
	`if(dirtySeg.size){dirtySeg.forEach(function(tr){syncTrack(tr,false,true,false);});dirtySeg.clear();}` +
	`if(dirtyTab.size){dirtyTab.forEach(function(tr){syncTrack(tr,true,true,false);});dirtyTab.clear();}` +
	`if(!rafPending){rafPending=true;requestAnimationFrame(function(){rafPending=false;syncFlip(document,false,false);syncAllScrollFades();scanCommentRows(false);bindToasts();});}` +
	`});` +
	`obs.observe(document.documentElement,{subtree:true,childList:true,attributes:true,attributeFilter:['class','aria-selected']});` +
	`}` +
	`function refresh(){syncFlip(document,false,true);syncAllScrollFades();scanCommentRows(true);bindToasts();}` +
	`function boot(){refresh();mountObservers();}` +
	`if(document.readyState==='loading'){document.addEventListener('DOMContentLoaded',boot,{once:true});}else{boot();}` +
	`window.AgentLiteMotion={__v:1,pingBook:pingBook,hasSeen:function(id){return pingBook.has(String(id));},reducedMotion:reducedMotion,sheenOnce:sheenOnce,blurSettle:blurSettle,staggerRows:staggerRows,updateScrollFade:updateScrollFade,syncFlip:syncFlip,refresh:refresh};` +
	`})();</script>`

const studioCollabBootScript = `<script id="__agentlite_collab_boot__">(function(){` +
	`function boot(){` +
	`if(window.__AL_STUDIO_COLLAB_MOUNTED__)return;` +
	`window.__AL_STUDIO_COLLAB_MOUNTED__=true;` +
	`var tab="";try{tab=sessionStorage.getItem("__al_tab_id__")||"";if(!tab){tab=Math.random().toString(36).slice(2,8);sessionStorage.setItem("__al_tab_id__",tab);}}catch(_){tab=Math.random().toString(36).slice(2,8);}` +
	`var qs=new URLSearchParams(window.location.search);` +
	`var wsUrlObj=new URL("_api/collab/ws",window.location.href);` +
	`wsUrlObj.protocol=(window.location.protocol==="https:"?"wss:":"ws:");` +
	`wsUrlObj.searchParams.set("tab",tab);` +
	`if(qs.get("al_name"))wsUrlObj.searchParams.set("name",qs.get("al_name"));` +
	`if(qs.get("al_kind"))wsUrlObj.searchParams.set("kind",qs.get("al_kind"));` +
	`function mount(){if(window.AgentLiteCollab&&window.AgentLiteCollab.mountCollabOverlay){window.__AL_STUDIO_COLLAB__=window.AgentLiteCollab.mountCollabOverlay({wsUrl:wsUrlObj.toString(),surface:window.location.pathname,showHud:true});}}` +
	`if(window.AgentLiteCollab){mount();return;}` +
	`var s=document.createElement("script");s.src="/_lan/collab-overlay.js";s.async=true;s.onload=mount;(document.head||document.documentElement).appendChild(s);` +
	`}` +
	`if(document.readyState==="loading"){document.addEventListener("DOMContentLoaded",boot,{once:true});}else{boot();}` +
	`})();</script>`

// InjectEditorHTML injects the optional LAN non-HTTPS `crypto.randomUUID` shim,
// the Agent Lite Theme 2.0 `matchMedia` / `data-theme` / `data-al-skin` early bridge,
// the 4-skin Quiet-M3E CSS custom property sheet, and the LAN multiplayer cursor +
// AI Agent trajectory overlay bootstrapper into an editor's `index.html`.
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

	tail := agentLiteStudioThemeCSS + studioMotionScript + studioCollabBootScript
	lower = strings.ToLower(out)
	if endHead := strings.Index(lower, "</head>"); endHead >= 0 {
		out = out[:endHead] + tail + out[endHead:]
	} else {
		out = out + tail
	}
	return out
}
