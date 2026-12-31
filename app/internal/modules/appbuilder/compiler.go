package appbuilder

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/evanw/esbuild/pkg/api"
)

// CompileDiagnostic reports an actionable file:line:col error or warning from esbuild.
type CompileDiagnostic struct {
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Column     int    `json:"column,omitempty"`
	LineText   string `json:"line_text,omitempty"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
}

// CompileResult holds the compiled ESM JavaScript bundle (with inline Source Map),
// extracted CSS, imported offline runtime specifiers, and any diagnostics.
type CompileResult struct {
	OK          bool                `json:"ok"`
	JS          string              `json:"js,omitempty"`
	CSS         string              `json:"css,omitempty"`
	Imports     []string            `json:"imports,omitempty"`
	DurationMs  float64             `json:"duration_ms"`
	Errors      []CompileDiagnostic `json:"errors,omitempty"`
	Warnings    []CompileDiagnostic `json:"warnings,omitempty"`
}

// FormatErrors renders a compact LLM-ready diagnostic summary for self-repair.
func (r CompileResult) FormatErrors() string {
	if len(r.Errors) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, e := range r.Errors {
		if i > 0 {
			sb.WriteByte('\n')
		}
		if e.File != "" && e.Line > 0 {
			fmt.Fprintf(&sb, "%s:%d:%d: error: %s", e.File, e.Line, e.Column, e.Message)
		} else if e.File != "" {
			fmt.Fprintf(&sb, "%s: error: %s", e.File, e.Message)
		} else {
			fmt.Fprintf(&sb, "error: %s", e.Message)
		}
		if e.LineText != "" {
			fmt.Fprintf(&sb, "\n  | %s", e.LineText)
		}
		if e.Suggestion != "" {
			fmt.Fprintf(&sb, "\n  hint: %s", e.Suggestion)
		}
	}
	return sb.String()
}

// CompileBundle compiles a single- or multi-file TSX/JSX/TS/JS/CSS SourceBundle
// completely in-memory using Go esbuild with zero host filesystem access and zero CDN imports.
func CompileBundle(bundle SourceBundle, distDir string) CompileResult {
	start := time.Now()
	norm, err := bundle.Normalized("", "", "")
	if err != nil {
		return CompileResult{
			OK:         false,
			DurationMs: float64(time.Since(start).Microseconds()) / 1000.0,
			Errors:     []CompileDiagnostic{{Message: err.Error()}},
		}
	}

	if preErrs := scanForbiddenImports(norm.Files); len(preErrs) > 0 {
		return CompileResult{
			OK:         false,
			DurationMs: float64(time.Since(start).Microseconds()) / 1000.0,
			Errors:     preErrs,
		}
	}

	avail := RuntimeAvailability(distDir)
	var vfsMu sync.Mutex
	usedExternals := map[string]bool{}
	cssByPath := map[string]string{}

	// Synthesize a smart bootstrap wrapper around norm.Entry:
	// - Auto-initializes Twind if available so Tailwind utility classes work out of the box!
	// - Mounts default-exported React component (`export default function App`) onto #root
	//   inside an ErrorBoundary that reports runtime crashes back to Viewer Shell & Trace,
	//   while staying harmless if the user's entry called createRoot() directly itself!
	const bootstrapVirtualPath = "__builder_bootstrap__.tsx"
	entryImport := "./" + norm.Entry
	bootstrapCode := fmt.Sprintf(`
import * as __BuilderSDK from "@builder/sdk";
import React from "react";
import { createRoot } from "react-dom/client";
import { setupTwind } from "twind";
import * as __EntryNS from %q;

try { setupTwind(); } catch (_) {}

class __BuilderErrorBoundary extends React.Component<any, { err: any }> {
  constructor(props: any) {
    super(props);
    this.state = { err: null };
  }
  static getDerivedStateFromError(err: any) {
    return { err };
  }
  componentDidCatch(err: any, info: any) {
    __BuilderSDK.ui.reportError({
      message: String(err?.message || err),
      stack: String(err?.stack || ""),
      componentStack: String(info?.componentStack || ""),
    });
  }
  render() {
    if (this.state.err) {
      return React.createElement(
        "div",
        { style: { padding: "20px", margin: "16px", borderRadius: "12px", border: "1px solid #e05252", background: "#fff5f5", color: "#7f1d1d", fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace", fontSize: "13px" } },
        React.createElement("div", { style: { fontWeight: 700, marginBottom: "8px" } }, "Runtime Render Error"),
        React.createElement("pre", { style: { whiteSpace: "pre-wrap", margin: 0 } }, String(this.state.err?.stack || this.state.err?.message || this.state.err))
      );
    }
    return this.props.children;
  }
}

const __DefaultExport = (__EntryNS as any)?.default || (__EntryNS as any)?.App;
const __rootEl = document.getElementById("root");
if (__DefaultExport && __rootEl && __rootEl.childElementCount === 0 && !(__rootEl as any).__builder_mounted) {
  (__rootEl as any).__builder_mounted = true;
  const __root = createRoot(__rootEl);
  const __el = typeof __DefaultExport === "function" || (typeof __DefaultExport === "object" && __DefaultExport.$$typeof)
    ? React.createElement(__DefaultExport)
    : __DefaultExport;
  __root.render(React.createElement(__BuilderErrorBoundary, null, __el));
}
`, entryImport)

	vfsPlugin := api.Plugin{
		Name: "builder-vfs",
		Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: `.*`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				spec := strings.TrimSpace(args.Path)
				if spec == bootstrapVirtualPath {
					return api.OnResolveResult{Path: bootstrapVirtualPath, Namespace: "vfs"}, nil
				}
				// 1. Block remote HTTP/HTTPS/protocol-relative imports strictly (100% offline rule).
				if strings.HasPrefix(spec, "http://") || strings.HasPrefix(spec, "https://") || strings.HasPrefix(spec, "//") {
					return api.OnResolveResult{
						Errors: []api.Message{{
							Text: fmt.Sprintf("remote CDN import %q is forbidden in offline Builder sandbox", spec),
							Notes: []api.Note{{
								Text: "Import built-in offline packages instead: react, recharts, three, d3, mermaid, twind, lucide-react, @builder/sdk",
							}},
						}},
					}, nil
				}
				if strings.HasPrefix(spec, "node:") {
					return api.OnResolveResult{
						Errors: []api.Message{{
							Text: fmt.Sprintf("Node.js builtin %q is not available in browser sandbox; use @builder/sdk (db, storage, blobs, embed, ui)", spec),
						}},
					}, nil
				}

				// 2. Relative imports within virtual SourceBundle.Files
				if strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") || strings.HasPrefix(spec, "/") {
					baseDir := "."
					if args.Importer != "" && args.Importer != bootstrapVirtualPath {
						baseDir = path.Dir(args.Importer)
					}
					joined := spec
					if !strings.HasPrefix(spec, "/") {
						joined = path.Join(baseDir, spec)
					}
					cleanCand, cerr := CleanRelFile(joined)
					if cerr != nil {
						return api.OnResolveResult{
							Errors: []api.Message{{Text: cerr.Error()}},
						}, nil
					}
					for _, cand := range expandVirtualCandidates(cleanCand) {
						if _, ok := norm.Files[cand]; ok {
							if strings.HasSuffix(strings.ToLower(cand), ".css") {
								return api.OnResolveResult{Path: cand, Namespace: "vfs-css"}, nil
							}
							return api.OnResolveResult{Path: cand, Namespace: "vfs"}, nil
						}
					}
					return api.OnResolveResult{
						Errors: []api.Message{{
							Text: fmt.Sprintf("local module %q not found in bundle files", spec),
						}},
					}, nil
				}

				// 3. Bare package specifiers -> check KnownOfflinePackages
				if _, known := KnownOfflinePackages[spec]; known {
					if !avail[spec] {
						return api.OnResolveResult{
							Errors: []api.Message{{
								Text: fmt.Sprintf("offline package %q is not installed in builder-dist yet (run scripts/build-builder-dist.sh)", spec),
							}},
						}, nil
					}
					vfsMu.Lock()
					usedExternals[spec] = true
					vfsMu.Unlock()
					return api.OnResolveResult{Path: spec, External: true}, nil
				}

				// Also allow bare import of another file in norm.Files if user omitted "./"
				if _, ok := norm.Files[spec]; ok {
					return api.OnResolveResult{Path: spec, Namespace: "vfs"}, nil
				}

				allowedList := sortedKnownPackages()
				return api.OnResolveResult{
					Errors: []api.Message{{
						Text: fmt.Sprintf("unsupported package %q in offline sandbox", spec),
						Notes: []api.Note{{
							Text: "Available offline packages: " + strings.Join(allowedList, ", "),
						}},
					}},
				}, nil
			})

			build.OnLoad(api.OnLoadOptions{Filter: `.*`, Namespace: "vfs"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
				if args.Path == bootstrapVirtualPath {
					return api.OnLoadResult{
						Contents: &bootstrapCode,
						Loader:   api.LoaderTSX,
					}, nil
				}
				src, ok := norm.Files[args.Path]
				if !ok {
					return api.OnLoadResult{}, fmt.Errorf("virtual file %q missing", args.Path)
				}
				return api.OnLoadResult{
					Contents: &src,
					Loader:   loaderForFile(args.Path),
				}, nil
			})

			build.OnLoad(api.OnLoadOptions{Filter: `.*`, Namespace: "vfs-css"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
				cssText := norm.Files[args.Path]
				vfsMu.Lock()
				cssByPath[args.Path] = fmt.Sprintf("/* %s */\n%s", args.Path, cssText)
				vfsMu.Unlock()
				rawJSON, _ := json.Marshal(cssText)
				shim := fmt.Sprintf(`
(function(){
  const id = "builder-css-" + %q;
  let el = document.getElementById(id);
  if (!el) {
    el = document.createElement("style");
    el.id = id;
    document.head.appendChild(el);
  }
  el.textContent = %s;
})();
export default {};
`, args.Path, string(rawJSON))
				return api.OnLoadResult{
					Contents: &shim,
					Loader:   api.LoaderJS,
				}, nil
			})
		},
	}

	// Collect any un-imported standalone styles.css / index.css automatically too.
	res := api.Build(api.BuildOptions{
		EntryPoints:       []string{bootstrapVirtualPath},
		Bundle:            true,
		Write:             false,
		Format:            api.FormatESModule,
		Target:            api.ES2022,
		JSX:               api.JSXAutomatic,
		JSXImportSource:   "react",
		Sourcemap:         api.SourceMapInline,
		SourcesContent:    api.SourcesContentInclude,
		MinifyWhitespace:  false,
		MinifyIdentifiers: false,
		MinifySyntax:      true,
		LogLevel:          api.LogLevelSilent,
		Plugins:           []api.Plugin{vfsPlugin},
	})

	durMs := float64(time.Since(start).Microseconds()) / 1000.0
	out := CompileResult{
		OK:         len(res.Errors) == 0,
		DurationMs: durMs,
		Errors:     convertMessages(res.Errors),
		Warnings:   convertMessages(res.Warnings),
	}
	if !out.OK {
		return out
	}

	cssPaths := make([]string, 0, len(cssByPath))
	for p := range cssByPath {
		cssPaths = append(cssPaths, p)
	}
	sort.Strings(cssPaths)
	cssChunks := make([]string, 0, len(cssPaths)+4)
	for _, p := range cssPaths {
		cssChunks = append(cssChunks, cssByPath[p])
	}

	for _, f := range res.OutputFiles {
		if strings.HasSuffix(f.Path, ".css") {
			cssChunks = append(cssChunks, string(f.Contents))
		} else {
			out.JS = string(f.Contents)
		}
	}
	for _, autoCSS := range []string{"styles.css", "style.css", "index.css", "app.css"} {
		if rawCSS, ok := norm.Files[autoCSS]; ok {
			if _, imported := cssByPath[autoCSS]; imported {
				continue
			}
			marker := fmt.Sprintf("/* %s */", autoCSS)
			already := false
			for _, c := range cssChunks {
				if strings.HasPrefix(c, marker) {
					already = true
					break
				}
			}
			if !already {
				cssChunks = append(cssChunks, marker+"\n"+rawCSS)
			}
		}
	}
	out.CSS = strings.Join(cssChunks, "\n\n")
	imports := make([]string, 0, len(usedExternals))
	for k := range usedExternals {
		imports = append(imports, k)
	}
	sort.Strings(imports)
	out.Imports = imports
	return out
}

func expandVirtualCandidates(clean string) []string {
	ext := strings.ToLower(path.Ext(clean))
	if ext != "" {
		return []string{clean}
	}
	return []string{
		clean,
		clean + ".tsx",
		clean + ".ts",
		clean + ".jsx",
		clean + ".js",
		clean + ".css",
		path.Join(clean, "index.tsx"),
		path.Join(clean, "index.ts"),
		path.Join(clean, "index.jsx"),
		path.Join(clean, "index.js"),
	}
}

func loaderForFile(p string) api.Loader {
	switch strings.ToLower(path.Ext(p)) {
	case ".ts":
		return api.LoaderTS
	case ".jsx":
		return api.LoaderJSX
	case ".js", ".mjs":
		return api.LoaderJS
	case ".json":
		return api.LoaderJSON
	default:
		return api.LoaderTSX
	}
}

func convertMessages(msgs []api.Message) []CompileDiagnostic {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]CompileDiagnostic, 0, len(msgs))
	for _, m := range msgs {
		d := CompileDiagnostic{Message: m.Text}
		if m.Location != nil {
			f := strings.TrimPrefix(m.Location.File, "vfs:")
			if f != "__builder_bootstrap__.tsx" {
				d.File = f
			}
			d.Line = m.Location.Line
			d.Column = m.Location.Column
			d.LineText = m.Location.LineText
			d.Suggestion = m.Location.Suggestion
		}
		if d.Suggestion == "" && len(m.Notes) > 0 {
			d.Suggestion = m.Notes[0].Text
		}
		out = append(out, d)
	}
	return out
}

func sortedKnownPackages() []string {
	out := make([]string, 0, len(KnownOfflinePackages))
	for k := range KnownOfflinePackages {
		if k == "react/jsx-dev-runtime" || k == "lucide" || k == "agentlite/builder" {
			continue
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var (
	staticForbiddenImportRe  = regexp.MustCompile(`(?m)(?:^|[;\n{}])\s*(?:import|export)\s+(?:[^;"']*?\s+from\s+)?["']((?:https?:|//|node:)[^"']+)["']`)
	dynamicForbiddenImportRe = regexp.MustCompile(`\bimport\s*\(\s*["']((?:https?:|//|node:)[^"']+)["']\s*\)`)
)

// scanForbiddenImports catches remote CDN and node:* module specifiers even when
// TypeScript would otherwise elide an unreferenced imported identifier before esbuild OnResolve.
func scanForbiddenImports(files map[string]string) []CompileDiagnostic {
	var diags []CompileDiagnostic
	names := make([]string, 0, len(files))
	for k := range files {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, fname := range names {
		ext := strings.ToLower(path.Ext(fname))
		switch ext {
		case ".tsx", ".ts", ".jsx", ".js", ".mjs":
		default:
			continue
		}
		src := files[fname]
		masked := maskJSCommentsPreserveLines(src)
		lines := strings.Split(src, "\n")
		checkMatches := func(re *regexp.Regexp) {
			for _, loc := range re.FindAllStringSubmatchIndex(masked, -1) {
				if len(loc) < 4 {
					continue
				}
				spec := src[loc[2]:loc[3]]
				lineNum := 1 + strings.Count(masked[:loc[2]], "\n")
				lineTxt := ""
				if lineNum-1 >= 0 && lineNum-1 < len(lines) {
					lineTxt = strings.TrimSpace(lines[lineNum-1])
				}
				msg := fmt.Sprintf("remote CDN import %q is forbidden in offline Builder sandbox", spec)
				hint := "Import built-in offline packages instead: react, recharts, three, d3, mermaid, twind, lucide-react, @builder/sdk"
				if strings.HasPrefix(spec, "node:") {
					msg = fmt.Sprintf("Node.js builtin %q is not available in browser sandbox; use @builder/sdk (db, storage, blobs, embed, ui)", spec)
				}
				diags = append(diags, CompileDiagnostic{
					File:       fname,
					Line:       lineNum,
					LineText:   lineTxt,
					Message:    msg,
					Suggestion: hint,
				})
			}
		}
		checkMatches(staticForbiddenImportRe)
		checkMatches(dynamicForbiddenImportRe)
	}
	return diags
}

func maskJSCommentsPreserveLines(src string) string {
	b := []byte(src)
	n := len(b)
	for i := 0; i < n; {
		ch := b[i]
		if ch == '"' || ch == '\'' || ch == '`' {
			quote := ch
			i++
			for i < n {
				if b[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if b[i] == quote {
					i++
					break
				}
				i++
			}
			continue
		}
		if ch == '/' && i+1 < n && b[i+1] == '/' {
			for i < n && b[i] != '\n' {
				b[i] = ' '
				i++
			}
			continue
		}
		if ch == '/' && i+1 < n && b[i+1] == '*' {
			b[i], b[i+1] = ' ', ' '
			i += 2
			for i < n {
				if b[i] == '*' && i+1 < n && b[i+1] == '/' {
					b[i], b[i+1] = ' ', ' '
					i += 2
					break
				}
				if b[i] != '\n' {
					b[i] = ' '
				}
				i++
			}
			continue
		}
		i++
	}
	return string(b)
}
