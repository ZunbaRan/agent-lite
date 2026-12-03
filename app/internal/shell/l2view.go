package shell

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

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
func (f *fragment) l2PluginView(c *ui.Context, p plugin.Plugin) bool {
	if p.ViewsPath == "" || p.SchemaPath == "" || f.s.pb == nil {
		return false
	}
	viewsSpec, err := plugindsl.LoadViews(p.ViewsPath)
	if err != nil {
		fine(c, "views.json error: "+err.Error())
		return true
	}
	schema, err := plugindsl.LoadSchema(p.SchemaPath)
	if err != nil {
		fine(c, "schema.pb.json error: "+err.Error())
		return true
	}
	vw, ok := viewsSpec.View(f.id)
	if !ok {
		fine(c, "No view defined for "+f.id)
		return true
	}
	col, ok := schema.Collection(vw.Collection)
	if !ok {
		fine(c, "Unknown collection "+vw.Collection)
		return true
	}

	s := f.s
	ctx := context.Background()
	_ = s.pb.EnsureSchema(ctx, schema)
	allRecs, err := s.pb.List(ctx, vw.Collection)
	if err != nil {
		fine(c, "Load failed: "+err.Error())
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
		ui.Row(c.Key("kpis")).Gap(7).Children(func() {
			for i, kpi := range vw.SummaryKPIs {
				pts := series
				if kpi.Op == "count" {
					pts = []float32{1, 2, float32(max(2, len(allRecs)))}
				}
				kit.SparklineKPI(c, i, pluginSeed, kpi.Label, plugindsl.EvalKPI(kpi, allRecs), "", "", pts)
			}
		})
	}

	if vw.Template == "summary" {
		ui.Scroll(c.Key("sum")).Grow(1).Children(func() {
			ui.Column(c).Gap(8).Children(func() {
				kit.SectionLabel(c, "Recent Activity")
				if len(allRecs) == 0 {
					kit.EmptyState(c, "No records yet.")
					return
				}
				for i, rec := range allRecs {
					if i >= 5 {
						break
					}
					title := firstNonEmptyField(rec.Data, col)
					kit.SurfaceCard(c.Key(rec.ID)).Children(func() {
						ui.Text(c, title).FontSize(12.5).FontWeight(650).SingleLine()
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
			tabsSeed(c, "l2filt", pluginSeed, &f.filter, filterOptions...)
		}
	}

	// 3. Inline Quick-Add bar
	if len(vw.QuickAdd) > 0 {
		if f.l2Drafts == nil {
			f.l2Drafts = map[string]string{}
		}
		ui.Row(c.Key("qadd")).Gap(6).AlignItems(ui.Center).Children(func() {
			submitted := false
			for i, qa := range vw.QuickAdd {
				qa := qa
				draft := f.l2Drafts[qa.Field]
				ph := qa.Placeholder
				if ph == "" {
					ph = qa.Field
				}
				in := field(ui.TextInput(c.Key(qa.Field), &draft).Placeholder(ph).Label("Quick add " + qa.Field)).MinWidth(0)
				if i == 0 {
					in.Grow(2)
				} else {
					in.Grow(1)
				}
				f.l2Drafts[qa.Field] = draft
				if in.Submitted() {
					submitted = true
				}
			}
			primaryVal := strings.TrimSpace(f.l2Drafts[vw.QuickAdd[0].Field])
			if (btnEl(c, "+", btnPrimary, true).Disabled(primaryVal == "").Clicked() || (submitted && primaryVal != "")) {
				payload := map[string]any{}
				for _, qa := range vw.QuickAdd {
					raw := strings.TrimSpace(f.l2Drafts[qa.Field])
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
					for _, qa := range vw.QuickAdd {
						f.l2Drafts[qa.Field] = ""
					}
					f.err = ""
					s.action(f, p.Manifest.ID+":record:created", fmt.Sprintf("user added %q to %s", fmt.Sprint(rec.Data[vw.TitleField]), p.Manifest.Name))
				} else {
					f.err = err.Error()
				}
			}
		})
	}
	if f.err != "" {
		ui.Text(c.Key("err"), f.err).FontSize(11.5).FontWeight(600).TextColor(theme.TomatoD)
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
	ui.Scroll(c.Key("rows")).Grow(1).Children(func() {
		ui.Column(c).Gap(6).Children(func() {
			if len(recs) == 0 {
				kit.EmptyState(c, "No items yet. Add one above.")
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

				row := ui.Row(c.Key(rec.ID)).Gap(8).Padding(8, 10).Radius(14).Background(theme.Paper2).
					AlignItems(ui.Center).Cursor(ui.CursorPointer)
				switch {
				case selected:
					row.Background(pluginSeed.Container).Border(1.5, pluginSeed.Primary.Alpha(0.42))
				case row.Hovered():
					row.Background(theme.Paper3)
				}
				row.Children(func() {
					if vw.CheckField != "" {
						done := plugindsl.AsBool(rec.Data[vw.CheckField])
						if f.checkbox(c, "ck"+rec.ID, "Toggle "+title, done) {
							_, _ = s.pb.Update(ctx, vw.Collection, rec.ID, map[string]any{vw.CheckField: !done})
							s.action(f, p.Manifest.ID+":record:toggled", fmt.Sprintf("user toggled %q in %s", title, p.Manifest.Name))
						}
					}
					body := ui.Column(c.Key("b"+rec.ID)).Grow(1).MinWidth(0).Gap(2).Label(title).Role(ui.RoleButton)
					if body.Children(func() {
						ui.Text(c, title).FontSize(12.8).FontWeight(650).SingleLine()
						if badge != "" || sub != "" {
							ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
								if badge != "" {
									kit.Pill(c, badge, "")
								}
								if sub != "" {
									kit.Muted(c, sub).SingleLine().Shrink(1)
								}
							})
						}
					}).Clicked() {
						s.openL2Sidecar(f, p, vw, rec)
					}
					if valTxt != "" {
						ui.Text(c, valTxt).Font(theme.Display).FontSize(13.5).FontWeight(800).FontFeatures("tnum").SingleLine()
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
			s.side.l2Drafts[k] = fmt.Sprint(v)
		}
	}
	s.openSidecar(master, "l2", rec.ID)
}

func (s *Shell) sidecarL2Body(c *ui.Context) {
	if s.pb == nil {
		return
	}
	p, ok := s.plugins.Get(s.side.l2Plugin)
	if !ok || p.SchemaPath == "" {
		kit.EmptyState(c, "Plugin unavailable.")
		return
	}
	schema, err := plugindsl.LoadSchema(p.SchemaPath)
	if err != nil {
		kit.EmptyState(c, err.Error())
		return
	}
	col, ok := schema.Collection(s.side.l2Collection)
	if !ok {
		kit.EmptyState(c, "Collection not found.")
		return
	}
	ctx := context.Background()
	recs, err := s.pb.List(ctx, col.Name)
	if err != nil {
		kit.EmptyState(c, err.Error())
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
		kit.EmptyState(c, "This record was deleted.")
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

	ui.Scroll(c.Key("l2ed")).Grow(1).Children(func() {
		ui.Column(c).Gap(9).Children(func() {
			for _, fld := range fields {
				fld := fld
				lbl := fld.Label
				if lbl == "" {
					lbl = fld.Name
				}
				kit.SectionLabel(c, lbl)
				switch fld.Type {
				case "bool":
					on := plugindsl.AsBool(s.side.l2Drafts[fld.Name])
					if sw(c, "l2b-"+fld.Name, lbl, &on) {
						s.side.l2Drafts[fld.Name] = strconv.FormatBool(on)
					}
				case "select":
					idx := max(0, slices.Index(fld.Options, s.side.l2Drafts[fld.Name]))
					if v, changed := seg(c, "l2s-"+fld.Name, idx, fld.Options...); changed {
						s.side.l2Drafts[fld.Name] = fld.Options[v]
					}
				default:
					val := s.side.l2Drafts[fld.Name]
					field(ui.TextInput(c.Key("l2i-"+fld.Name), &val).Label("Edit " + lbl))
					s.side.l2Drafts[fld.Name] = val
				}
			}
		})
	})

	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		if btnEl(c, "Save", btnPrimary, true).Clicked() {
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
		}
		ui.Spacer(c)
		if btnEl(c, "Delete", btnGhost, true).Clicked() {
			if err := s.pb.Delete(ctx, col.Name, cur.ID); err == nil {
				s.toast("Deleted record")
				s.closeSidecar()
			}
		}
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
