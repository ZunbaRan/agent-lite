package shell

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/card"
	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
	"agentlite/internal/plugindsl"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// l2PluginView renders a declarative L2 self-built App backed by views.json,
// schema.pb.json, and pbhost (on-demand PocketBase / atomic local store).
func (f *fragment) l2PluginView(p plugin.Plugin) bool {
	if p.ViewsPath == "" || p.SchemaPath == "" || f.s.pb == nil {
		return false
	}
	viewsSpec, err := plugindsl.LoadViews(p.ViewsPath)
	if err != nil {
		fine("views.json error: " + err.Error())
		return true
	}
	schema, err := plugindsl.LoadSchema(p.SchemaPath)
	if err != nil {
		fine("schema.pb.json error: " + err.Error())
		return true
	}
	vw, ok := viewsSpec.View(f.id)
	if !ok {
		fine("No view defined for " + f.id)
		return true
	}
	s := f.s
	if vw.Template == "splash" {
		ctx := context.Background()
		_ = s.pb.EnsureSchema(ctx, schema)
		heroNum := ""
		heroCap := ""
		if vw.Collection != "" {
			if recs, err := s.pb.List(ctx, vw.Collection); err == nil {
				heroNum = fmt.Sprintf("%d", len(recs))
				heroCap = "ITEMS"
			}
		}
		targetView := vw.TargetView
		if targetView == "" {
			targetView = p.Manifest.PrimaryView
		}
		cta := vw.CTALabel
		if cta == "" {
			cta = fmt.Sprintf(s.tr("打开 %s", "Open %s"), p.Manifest.Name)
		}
		hl := vw.Headline
		if hl == "" {
			hl = p.Manifest.Name
		}
		sub := vw.Subtitle
		if sub == "" {
			sub = p.Manifest.Description
		}
		seedName := p.Manifest.Tone
		if seedName == "" {
			seedName = theme.SeedTeal
		}
		artKind := vw.ArtKind
		if artKind == "" {
			artKind = "ring"
		}
		var links []splashLink
		for _, lk := range vw.QuickLinks {
			links = append(links, splashLink{Label: lk.Label, TargetView: lk.TargetView, Params: lk.Params})
		}
		f.renderSplashSurface(splashSpec{
			AppID: p.Manifest.ID, Title: p.Manifest.Name, Kicker: vw.Kicker,
			Headline: hl, Subtitle: sub, HeroNum: heroNum, HeroCaption: heroCap,
			ArtKind: artKind, Seed: seedName, IconName: p.Manifest.Icon,
			CTALabel: cta, TargetView: targetView, Links: links,
		})
		return true
	}
	col, ok := schema.Collection(vw.Collection)
	if !ok {
		fine("Unknown collection " + vw.Collection)
		return true
	}

	ctx := context.Background()
	_ = s.pb.EnsureSchema(ctx, schema)
	allRecs, err := s.pb.List(ctx, vw.Collection)
	if err != nil {
		fine("Load failed: " + err.Error())
		return true
	}

	// 1. Live-aggregated V6 SparklineKPI strip (locked to plugin's single SeedPalette).
	pluginSeed := theme.Seed(p.Manifest.Tone)
	if p.Manifest.Tone == "" {
		pluginSeed = theme.Seed(p.Manifest.ID)
	}
	if len(vw.SummaryKPIs) > 0 {
		var series []float32
		for i := len(allRecs) - 1; i >= 0; i-- {
			if vw.ValueField != "" {
				series = append(series, float32(plugindsl.AsFloat(allRecs[i].Data[vw.ValueField])))
			}
		}
		if len(series) < 2 {
			series = []float32{1, 1.4, 1.2, 1.8}
		}
		ui.Row().Key("kpis").Style(style.Gap(7)).Children(func() {
			for i, kpi := range vw.SummaryKPIs {
				pts := series
				if kpi.Op == "count" {
					pts = []float32{1, 2, float32(max(2, len(allRecs)))}
				}
				kit.SparklineKPI(i, pluginSeed, kpi.Label, plugindsl.EvalKPI(kpi, allRecs), "", "", pts)
			}
		})
	}

	if vw.Template == "summary" {
		ui.ScrollView().Key("sum").Style(style.Grow(1)).Children(func() {
			ui.Column().Style(style.Gap(8)).Children(func() {
				kit.SectionLabel("Recent Activity")
				if len(allRecs) == 0 {
					kit.EmptyState("No records yet.")
					return
				}
				for i, rec := range allRecs {
					if i >= 5 {
						break
					}
					title := firstNonEmptyField(rec.Data, col)
					kit.SurfaceCard().Key(rec.ID).Children(func() {
						ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(650), style.SingleLine(true))
					})
				}
			})
		})
		return true
	}

	// 2. Optional category/stage filter pills
	var filterOptions []string
	if vw.FilterField != "" {
		if fld, ok := findField(col, vw.FilterField); ok && len(fld.Options) > 0 {
			filterOptions = append([]string{"All"}, fld.Options...)
			if f.filter < 0 || f.filter >= len(filterOptions) {
				f.filter = 0
			}
			tabsSeed("l2filt", pluginSeed, f.filter, func(idx int) {
				f.filter = idx
				s.invalidate()
			}, filterOptions...)
		}
	}

	// 3. Inline Quick-Add bar
	if len(vw.QuickAdd) > 0 {
		if f.l2Drafts == nil {
			f.l2Drafts = map[string]string{}
		}
		ui.Row().Key("qadd").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			sigs := make([]*ui.Signal[string], len(vw.QuickAdd))
			for i, qa := range vw.QuickAdd {
				val := f.l2Drafts[qa.Field]
				sigs[i] = s.strSig(f.inst+":l2:"+qa.Field, &val)
			}
			submit := func() {
				primaryVal := strings.TrimSpace(sigs[0].Peek())
				if primaryVal == "" {
					return
				}
				payload := map[string]any{}
				for i, qa := range vw.QuickAdd {
					raw := strings.TrimSpace(sigs[i].Peek())
					f.l2Drafts[qa.Field] = raw
					if raw == "" {
						continue
					}
					if fld, ok := findField(col, qa.Field); ok && fld.Type == "number" {
						payload[qa.Field] = plugindsl.AsFloat(raw)
					} else {
						payload[qa.Field] = raw
					}
				}
				// Apply active filter category when creating an item inside a filtered tab.
				if vw.FilterField != "" && f.filter > 0 && f.filter < len(filterOptions) {
					if _, set := payload[vw.FilterField]; !set {
						payload[vw.FilterField] = filterOptions[f.filter]
					}
				}
				if rec, err := s.pb.Create(ctx, vw.Collection, payload); err == nil {
					for i, qa := range vw.QuickAdd {
						f.l2Drafts[qa.Field] = ""
						sigs[i].Set("")
					}
					f.err = ""
					s.action(f, p.Manifest.ID+":record:created", fmt.Sprintf("user added %q to %s", fmt.Sprint(rec.Data[vw.TitleField]), p.Manifest.Name))
					s.invalidate()
				} else {
					f.err = err.Error()
					s.invalidate()
				}
			}
			for i, qa := range vw.QuickAdd {
				i, qa := i, qa
				ph := qa.Placeholder
				if ph == "" {
					ph = qa.Field
				}
				grow := float32(1)
				if i == 0 {
					grow = 2
				}
				sig := sigs[i]
				field(ui.TextInput(sig).Placeholder(ph).OnSubmit(submit).Key(qa.Field).Label("Quick add "+qa.Field).OnChange(func() {
					f.l2Drafts[qa.Field] = sig.Peek()
				})).Style(style.MinWidth(0), style.Grow(grow))
			}
			btnEl("+", btnPrimary, true).Disabled(func() bool {
				return strings.TrimSpace(sigs[0].Get()) == ""
			}).OnClick(submit)
		})
	}
	if f.err != "" {
		ui.Text(f.err).Key("err").Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
	}

	// Filter records
	var recs []pbhost.Record
	for _, r := range allRecs {
		if vw.FilterField != "" && f.filter > 0 && f.filter < len(filterOptions) {
			if fmt.Sprint(r.Data[vw.FilterField]) != filterOptions[f.filter] {
				continue
			}
		}
		recs = append(recs, r)
	}

	// 4. Master-Detail list rows (locked to pluginSeed)
	ui.ScrollView().Key("rows").Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(6)).Children(func() {
			if len(recs) == 0 {
				kit.EmptyState("No items yet. Add one above.")
				return
			}
			for _, rec := range recs {
				rec := rec
				selected := s.side.master == f && s.side.kind == "l2" && s.side.itemID == rec.ID
				title := fmt.Sprint(rec.Data[vw.TitleField])
				sub := ""
				if vw.SubtitleField != "" && rec.Data[vw.SubtitleField] != nil {
					sub = fmt.Sprint(rec.Data[vw.SubtitleField])
				}
				badge := ""
				if vw.BadgeField != "" && rec.Data[vw.BadgeField] != nil {
					badge = fmt.Sprint(rec.Data[vw.BadgeField])
				}
				valTxt := ""
				if vw.ValueField != "" && rec.Data[vw.ValueField] != nil {
					valTxt = vw.ValuePrefix + formatVal(rec.Data[vw.ValueField])
				}

				rowSt := style.Of(style.Gap(8), style.Padding(8, 10), style.Radius(14), style.Background(theme.Paper2), style.Align(style.Center), style.Cursor(style.CursorPointer))
				if selected {
					rowSt = style.Of(rowSt, style.Background(pluginSeed.Container), style.BorderWidth(1.5), style.BorderColor(pluginSeed.Primary.Alpha(0.42)))
				} else {
					rowSt = style.Of(rowSt, style.Hover(style.Background(theme.Paper3)))
				}
				row := ui.Row().Key(rec.ID).Style(rowSt)
				row.Children(func() {
					if vw.CheckField != "" {
						done := plugindsl.AsBool(rec.Data[vw.CheckField])
						f.checkbox("ck"+rec.ID, "Toggle "+title, done).OnClick(func() {
							_, _ = s.pb.Update(ctx, vw.Collection, rec.ID, map[string]any{vw.CheckField: !done})
							s.action(f, p.Manifest.ID+":record:toggled", fmt.Sprintf("user toggled %q in %s", title, p.Manifest.Name))
							s.invalidate()
						})
					}
					body := ui.Column().Key("b"+rec.ID).Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Label(title).Role(ui.RoleButton)
					body.Children(func() {
						ui.Text(title).Style(style.FontSize(12.8), style.FontWeight(650), style.SingleLine(true))
						if badge != "" || sub != "" {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								if badge != "" {
									kit.Pill(badge, "")
								}
								if sub != "" {
									kit.Muted(sub).Style(style.SingleLine(true), style.Shrink(1))
								}
							})
						}
					}).OnClick(func() {
						s.openL2Sidecar(f, p, vw, rec)
					})
					if valTxt != "" {
						ui.Text(valTxt).Style(style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(800), style.FontFeatures("tnum"), style.SingleLine(true))
					}
				})
			}
		})
	})
	return true
}

func (s *Shell) openL2Sidecar(master *fragment, p plugin.Plugin, vw plugindsl.ViewSpec, rec pbhost.Record) {
	s.side.l2Plugin = p.Manifest.ID
	s.side.l2Collection = vw.Collection
	s.side.l2Fields = slices.Clone(vw.DetailFields)
	s.side.l2Drafts = map[string]string{}
	for k, v := range rec.Data {
		if v != nil {
			val := fmt.Sprint(v)
			s.side.l2Drafts[k] = val
			s.setStr("side:l2:"+k, nil, val)
		}
	}
	s.openSidecar(master, "l2", rec.ID)
}

func (s *Shell) sidecarL2Body() {
	if s.pb == nil {
		return
	}
	p, ok := s.plugins.Get(s.side.l2Plugin)
	if !ok || p.SchemaPath == "" {
		kit.EmptyState("Plugin unavailable.")
		return
	}
	schema, err := plugindsl.LoadSchema(p.SchemaPath)
	if err != nil {
		kit.EmptyState(err.Error())
		return
	}
	col, ok := schema.Collection(s.side.l2Collection)
	if !ok {
		kit.EmptyState("Collection not found.")
		return
	}
	ctx := context.Background()
	recs, err := s.pb.List(ctx, col.Name)
	if err != nil {
		kit.EmptyState(err.Error())
		return
	}
	var cur *pbhost.Record
	for i := range recs {
		if recs[i].ID == s.side.itemID {
			cur = &recs[i]
			break
		}
	}
	if cur == nil {
		kit.EmptyState("This record was deleted.")
		return
	}

	fields := col.Fields
	if len(s.side.l2Fields) > 0 {
		var ordered []pbhost.FieldSpec
		for _, name := range s.side.l2Fields {
			if fld, ok := findField(col, name); ok {
				ordered = append(ordered, fld)
			}
		}
		if len(ordered) > 0 {
			fields = ordered
		}
	}

	if s.side.l2Drafts == nil {
		s.side.l2Drafts = map[string]string{}
	}

	ui.ScrollView().Key("l2ed").Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(9)).Children(func() {
			for _, fld := range fields {
				fld := fld
				lbl := fld.Label
				if lbl == "" {
					lbl = fld.Name
				}
				kit.SectionLabel(lbl)
				switch fld.Type {
				case "bool":
					on := plugindsl.AsBool(s.side.l2Drafts[fld.Name])
					sw("l2b-"+fld.Name, lbl, on, func(next bool) {
						s.side.l2Drafts[fld.Name] = strconv.FormatBool(next)
						s.invalidate()
					})
				case "select":
					idx := max(0, slices.Index(fld.Options, s.side.l2Drafts[fld.Name]))
					seg("l2s-"+fld.Name, idx, func(v int) {
						s.side.l2Drafts[fld.Name] = fld.Options[v]
						s.invalidate()
					}, fld.Options...)
				default:
					val := s.side.l2Drafts[fld.Name]
					sig := s.strSig("side:l2:"+fld.Name, &val)
					field(ui.TextInput(sig).Key("l2i-" + fld.Name).Label("Edit " + lbl).OnChange(func() {
						s.side.l2Drafts[fld.Name] = sig.Peek()
					}))
				}
			}
		})
	})

	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		btnEl("Save", btnPrimary, true).OnClick(func() {
			patch := map[string]any{}
			for _, fld := range fields {
				raw := s.side.l2Drafts[fld.Name]
				switch fld.Type {
				case "number":
					patch[fld.Name] = plugindsl.AsFloat(raw)
				case "bool":
					patch[fld.Name] = plugindsl.AsBool(raw)
				default:
					patch[fld.Name] = strings.TrimSpace(raw)
				}
			}
			if _, err := s.pb.Update(ctx, col.Name, cur.ID, patch); err == nil {
				s.toast("Saved changes")
				s.invalidate()
			}
		})
		ui.Spacer()
		btnEl("Delete", btnGhost, true).OnClick(func() {
			if err := s.pb.Delete(ctx, col.Name, cur.ID); err == nil {
				s.toast("Deleted record")
				s.closeSidecar()
			}
		})
	})
}

func (s *Shell) l2SidecarTearOffCard() *card.Card {
	if s.pb == nil {
		return nil
	}
	p, ok := s.plugins.Get(s.side.l2Plugin)
	if !ok {
		return nil
	}
	recs, err := s.pb.List(context.Background(), s.side.l2Collection)
	if err != nil {
		return nil
	}
	for _, r := range recs {
		if r.ID == s.side.itemID {
			var pairs [][2]string
			for k, v := range r.Data {
				if v != nil && fmt.Sprint(v) != "" {
					pairs = append(pairs, [2]string{k, fmt.Sprint(v)})
				}
			}
			return &card.Card{
				Title:  p.Manifest.Name + " Item",
				Tone:   p.Manifest.Tone,
				Blocks: []card.Block{{Type: "kv", Pairs: pairs}},
			}
		}
	}
	return nil
}

func findField(col pbhost.CollectionSpec, name string) (pbhost.FieldSpec, bool) {
	for _, f := range col.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return pbhost.FieldSpec{}, false
}

func firstNonEmptyField(data map[string]any, col pbhost.CollectionSpec) string {
	for _, f := range col.Fields {
		if v := strings.TrimSpace(fmt.Sprint(data[f.Name])); v != "" && v != "<nil>" {
			return v
		}
	}
	return "Record"
}

func formatVal(v any) string {
	switch x := v.(type) {
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return fmt.Sprintf("%.2f", x)
	default:
		return fmt.Sprint(v)
	}
}
