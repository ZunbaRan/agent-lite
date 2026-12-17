package uikit

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/pbhost"
	"agentlite/internal/plugindsl"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// NodeSpec defines a JSON-serializable uikit declarative component tree node.
// Both native JSON views and legacy plugindsl.ViewSpec templates ("splash",
// "master_detail", "summary") compile to and render through NodeSpec.
type NodeSpec struct {
	Type        string            `json:"type"` // column|row|scroll|pin_scope|section_label|text|muted|pill|kpi|kpi_row|button|toggle|text_field|segmented|quick_add|record_list|splash
	ID          string            `json:"id,omitempty"`
	Label       string            `json:"label,omitempty"`
	Subtitle    string            `json:"subtitle,omitempty"`
	Text        string            `json:"text,omitempty"`
	Value       string            `json:"value,omitempty"`
	Suffix      string            `json:"suffix,omitempty"`
	Placeholder string            `json:"placeholder,omitempty"`
	Variant     string            `json:"variant,omitempty"`
	Action      string            `json:"action,omitempty"`
	Args        map[string]any    `json:"args,omitempty"`
	Detachable  bool              `json:"detachable,omitempty"`
	Gap         float32           `json:"gap,omitempty"`
	Grow        float32           `json:"grow,omitempty"`
	Options     []string          `json:"options,omitempty"`
	StateKey    string            `json:"state_key,omitempty"`
	Children    []NodeSpec        `json:"children,omitempty"`

	// Data-bound declarative specs for L2 collection views
	Collection    string                    `json:"collection,omitempty"`
	TitleField    string                    `json:"title_field,omitempty"`
	SubtitleField string                    `json:"subtitle_field,omitempty"`
	BadgeField    string                    `json:"badge_field,omitempty"`
	ValueField    string                    `json:"value_field,omitempty"`
	ValuePrefix   string                    `json:"value_prefix,omitempty"`
	CheckField    string                    `json:"check_field,omitempty"`
	FilterField   string                    `json:"filter_field,omitempty"`
	MaxRows       int                       `json:"max_rows,omitempty"`
	KPIs          []plugindsl.SummaryKPI    `json:"kpis,omitempty"`
	QuickAdd      []plugindsl.QuickAddItem  `json:"quick_add,omitempty"`
	FieldTypes    map[string]string         `json:"field_types,omitempty"`
	Kicker        string                    `json:"kicker,omitempty"`
	Headline      string                    `json:"headline,omitempty"`
	TargetView    string                    `json:"target_view,omitempty"`
	QuickLinks    []plugindsl.SplashLink    `json:"quick_links,omitempty"`
	Params        map[string]string         `json:"params,omitempty"`
}

// ParseDeclarativeTree parses a JSON uikit component tree.
func ParseDeclarativeTree(raw []byte) (NodeSpec, error) {
	var n NodeSpec
	if err := json.Unmarshal(raw, &n); err != nil {
		return NodeSpec{}, fmt.Errorf("uikit: parse declarative tree: %w", err)
	}
	if strings.TrimSpace(n.Type) == "" {
		return NodeSpec{}, fmt.Errorf("uikit: declarative root node requires type")
	}
	return n, nil
}

// CompileViewSpec compiles a legacy plugindsl.ViewSpec ("splash" | "master_detail" | "summary")
// into a native uikit.NodeSpec component tree with 100% backward compatibility.
func CompileViewSpec(appID, appName, appDesc, primaryView string, schema pbhost.Schema, vw plugindsl.ViewSpec) (NodeSpec, error) {
	tpl := strings.TrimSpace(vw.Template)
	if tpl == "" {
		tpl = "master_detail"
	}
	switch tpl {
	case "splash":
		target := vw.TargetView
		if target == "" {
			target = primaryView
		}
		cta := vw.CTALabel
		if cta == "" {
			if appName != "" {
				cta = "Open " + appName
			} else {
				cta = "Open"
			}
		}
		hl := vw.Headline
		if hl == "" {
			hl = appName
		}
		sub := vw.Subtitle
		if sub == "" {
			sub = appDesc
		}
		return NodeSpec{
			Type:       "splash",
			ID:         vw.ID,
			Collection: vw.Collection,
			Kicker:     vw.Kicker,
			Headline:   hl,
			Subtitle:   sub,
			Label:      cta,
			TargetView: target,
			QuickLinks: vw.QuickLinks,
		}, nil

	case "summary":
		var children []NodeSpec
		if len(vw.SummaryKPIs) > 0 {
			children = append(children, NodeSpec{
				Type:       "kpi_row",
				ID:         vw.ID + ":kpis",
				Collection: vw.Collection,
				ValueField: vw.ValueField,
				KPIs:       vw.SummaryKPIs,
			})
		}
		children = append(children, NodeSpec{
			Type:       "scroll",
			ID:         vw.ID + ":sum-scroll",
			Grow:       1,
			Children: []NodeSpec{
				{Type: "section_label", Text: "Recent Activity"},
				{
					Type:       "record_list",
					ID:         vw.ID + ":recent",
					Collection: vw.Collection,
					TitleField: vw.TitleField,
					MaxRows:    5,
				},
			},
		})
		return NodeSpec{
			Type:     "column",
			ID:       vw.ID,
			Gap:      10,
			Grow:     1,
			Children: children,
		}, nil

	case "master_detail":
		col, hasCol := schema.Collection(vw.Collection)
		fieldTypes := map[string]string{}
		var filterOpts []string
		if hasCol {
			for _, f := range col.Fields {
				fieldTypes[f.Name] = f.Type
				if vw.FilterField != "" && f.Name == vw.FilterField && len(f.Options) > 0 {
					filterOpts = append([]string{"All"}, f.Options...)
				}
			}
		}

		var children []NodeSpec
		if len(vw.SummaryKPIs) > 0 {
			children = append(children, NodeSpec{
				Type:       "kpi_row",
				ID:         vw.ID + ":kpis",
				Collection: vw.Collection,
				ValueField: vw.ValueField,
				KPIs:       vw.SummaryKPIs,
			})
		}
		filterStateKey := "filter:" + vw.ID
		if len(filterOpts) > 0 {
			children = append(children, NodeSpec{
				Type:     "segmented",
				ID:       vw.ID + ":filter",
				StateKey: filterStateKey,
				Options:  filterOpts,
			})
		}
		if len(vw.QuickAdd) > 0 {
			children = append(children, NodeSpec{
				Type:        "quick_add",
				ID:          vw.ID + ":qadd",
				Collection:  vw.Collection,
				QuickAdd:    vw.QuickAdd,
				FieldTypes:  fieldTypes,
				FilterField: vw.FilterField,
				Options:     filterOpts,
				StateKey:    filterStateKey,
			})
		}
		children = append(children, NodeSpec{
			Type: "scroll",
			ID:   vw.ID + ":rows-scroll",
			Grow: 1,
			Children: []NodeSpec{{
				Type:          "record_list",
				ID:            vw.ID + ":rows",
				Collection:    vw.Collection,
				TitleField:    vw.TitleField,
				SubtitleField: vw.SubtitleField,
				BadgeField:    vw.BadgeField,
				ValueField:    vw.ValueField,
				ValuePrefix:   vw.ValuePrefix,
				CheckField:    vw.CheckField,
				FilterField:   vw.FilterField,
				Options:       filterOpts,
				StateKey:      filterStateKey,
			}},
		})
		return NodeSpec{
			Type:     "column",
			ID:       vw.ID,
			Gap:      8,
			Grow:     1,
			Children: children,
		}, nil

	default:
		return NodeSpec{}, fmt.Errorf("uikit: unsupported ViewSpec template %q", vw.Template)
	}
}

// RenderDeclarative renders a compiled NodeSpec tree inside ctx.
func RenderDeclarative(ctx *Context, node NodeSpec) {
	if ctx == nil {
		ctx = NewContext(ContextConfig{})
	}
	lk := ctx.LiveLook()
	key := node.ID
	if key == "" {
		key = node.Type + ":" + node.Label + node.Text
	}

	switch node.Type {
	case "column":
		gap := node.Gap
		if gap <= 0 {
			gap = lk.GapTight
		}
		st := style.Of(style.Width(style.Fill), style.Gap(gap))
		if node.Grow > 0 {
			st = style.Of(st, style.Grow(node.Grow))
		}
		ui.Column().Key("col:" + key).Style(st).Children(func() {
			for _, ch := range node.Children {
				RenderDeclarative(ctx, ch)
			}
		})

	case "row":
		gap := node.Gap
		if gap <= 0 {
			gap = lk.GapTight
		}
		ui.Row().Key("row:" + key).Style(style.Width(style.Fill), style.Gap(gap), style.Align(style.Center)).Children(func() {
			for _, ch := range node.Children {
				RenderDeclarative(ctx, ch)
			}
		})

	case "scroll":
		grow := node.Grow
		if grow <= 0 {
			grow = 1
		}
		ui.ScrollView().Key("scr:" + key).Style(style.Grow(grow), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(lk.GapTight)).Children(func() {
				for _, ch := range node.Children {
					RenderDeclarative(ctx, ch)
				}
			})
		})

	case "pin_scope":
		PinScope(ctx, key, PinSpec{
			Label:         node.Label,
			Detachable:    node.Detachable,
			ShowPinButton: node.Detachable,
		}, func(child *Context) {
			for _, ch := range node.Children {
				RenderDeclarative(child, ch)
			}
		})

	case "section_label":
		txt := node.Text
		if txt == "" {
			txt = node.Label
		}
		kit.SectionLabel(txt)

	case "text":
		txt := node.Text
		if txt == "" {
			txt = node.Label
		}
		ui.Text(txt).Key("txt:" + key).Style(style.FontSize(lk.Type.Body), style.TextColor(theme.Ink))

	case "muted", "empty":
		txt := node.Text
		if txt == "" {
			txt = node.Label
		}
		kit.Muted(txt)

	case "pill":
		kit.Pill(node.Label, node.Variant)

	case "kpi":
		KPITile(ctx, key, KPISpec{
			Label:  node.Label,
			Value:  node.Value,
			Suffix: node.Suffix,
			Meta:   node.Subtitle,
			Action: node.Action,
			Args:   node.Args,
		})

	case "button":
		ActionButton(ctx, key, ActionBind{
			Label:      node.Label,
			Subtitle:   node.Subtitle,
			Action:     node.Action,
			Args:       node.Args,
			Variant:    node.Variant,
			Detachable: node.Detachable,
		})

	case "toggle":
		sk := node.StateKey
		if sk == "" {
			sk = "toggle:" + key
		}
		Toggle(ctx, key, StateBind[bool]{
			Label: node.Label,
			Get:   func() bool { return ctx.StateBag.GetBool(sk) },
			Set:   func(v bool) { ctx.StateBag.SetBool(sk, v) },
		}, ActionBind{
			Action:   node.Action,
			Args:     node.Args,
			Subtitle: node.Subtitle,
		})

	case "text_field":
		TextField(ctx, key, FieldBind{
			Placeholder: node.Placeholder,
			Label:       node.Label,
			Action:      node.Action,
			Grow:        node.Grow,
			ClearOnSend: node.Action != "",
		})

	case "segmented":
		if len(node.Options) == 0 {
			return
		}
		sk := node.StateKey
		if sk == "" {
			sk = "seg:" + key
		}
		activeIdx := ctx.StateBag.GetInt(sk)
		if activeIdx < 0 || activeIdx >= len(node.Options) {
			activeIdx = 0
		}
		opts := make([]kit.ConnectedOption, len(node.Options))
		for i, opt := range node.Options {
			opts[i] = kit.ConnectedOption{ID: strconv.Itoa(i), Label: opt}
		}
		kit.ConnectedGroup("seg:"+key, lk.Identity, opts, strconv.Itoa(activeIdx), func(sel string) {
			idx, _ := strconv.Atoi(sel)
			ctx.StateBag.SetInt(sk, idx)
		})

	case "kpi_row":
		recs := loadDeclarativeRecords(ctx, node.Collection)
		var series []float32
		for i := len(recs) - 1; i >= 0; i-- {
			if node.ValueField != "" {
				series = append(series, float32(plugindsl.AsFloat(recs[i].Data[node.ValueField])))
			}
		}
		if len(series) < 2 {
			series = []float32{1, 1.4, 1.2, 1.8}
		}
		ui.Row().Key("kpis:" + key).Style(style.Width(style.Fill), style.Gap(7)).Children(func() {
			for i, kpi := range node.KPIs {
				pts := series
				if kpi.Op == "count" {
					pts = []float32{1, 2, float32(max(2, len(recs)))}
				}
				KPITile(ctx.Child(), fmt.Sprintf("%s-%d", key, i), KPISpec{
					Label:  kpi.Label,
					Value:  plugindsl.EvalKPI(kpi, recs),
					Points: pts,
				})
			}
		})

	case "quick_add":
		renderDeclarativeQuickAdd(ctx, key, node)

	case "record_list":
		renderDeclarativeRecordList(ctx, key, node)

	case "splash":
		renderDeclarativeSplash(ctx, key, node)
	}
}

func resolveDeclarativeCollection(ctx *Context, collection string) (*pbhost.Host, string) {
	if ctx == nil || ctx.Container == nil || ctx.Container.Host() == nil || strings.TrimSpace(collection) == "" {
		return nil, ""
	}
	pb := ctx.Container.Host()
	c := context.Background()
	// Check app-namespaced collection first if it has records or schema; fall back to direct L2 collection name.
	if ctx.AppID != "" {
		nsCol := ctx.Container.Storage(ctx.AppID).CollectionName(collection)
		if n, err := pb.Count(c, nsCol); err == nil && n > 0 {
			return pb, nsCol
		}
		if nRaw, err := pb.Count(c, collection); err == nil && nRaw > 0 {
			return pb, collection
		}
		// If app declares this collection in AppDescriptor, prefer namespaced; else direct.
		if app, ok := ctx.Container.App(ctx.AppID); ok {
			for _, col := range app.Collections {
				if col.Name == collection {
					return pb, nsCol
				}
			}
		}
	}
	return pb, collection
}

func loadDeclarativeRecords(ctx *Context, collection string) []pbhost.Record {
	pb, colName := resolveDeclarativeCollection(ctx, collection)
	if pb == nil || colName == "" {
		return nil
	}
	recs, err := pb.List(context.Background(), colName)
	if err != nil {
		return nil
	}
	return recs
}

func renderDeclarativeQuickAdd(ctx *Context, key string, node NodeSpec) {
	if len(node.QuickAdd) == 0 {
		return
	}
	ui.Row().Key("qadd:" + key).Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
		submit := func() {
			pb, colName := resolveDeclarativeCollection(ctx, node.Collection)
			if pb == nil || colName == "" {
				return
			}
			firstID := key + ":" + node.QuickAdd[0].Field
			primary := strings.TrimSpace(ctx.StateBag.GetString("draft:" + firstID))
			if primary == "" {
				return
			}
			payload := map[string]any{}
			for _, qa := range node.QuickAdd {
				fid := key + ":" + qa.Field
				raw := strings.TrimSpace(ctx.StateBag.GetString("draft:" + fid))
				if raw == "" {
					continue
				}
				if node.FieldTypes != nil && node.FieldTypes[qa.Field] == "number" {
					payload[qa.Field] = plugindsl.AsFloat(raw)
				} else {
					payload[qa.Field] = raw
				}
			}
			if node.FilterField != "" && node.StateKey != "" {
				idx := ctx.StateBag.GetInt(node.StateKey)
				if idx > 0 && idx < len(node.Options) {
					if _, exists := payload[node.FilterField]; !exists {
						payload[node.FilterField] = node.Options[idx]
					}
				}
			}
			if _, err := pb.Create(context.Background(), colName, payload); err == nil {
				for _, qa := range node.QuickAdd {
					fid := key + ":" + qa.Field
					ctx.StateBag.SetString("draft:"+fid, "")
					if rawSig, ok := ctx.StateBag.GetAny("sig:" + fid); ok {
						if sig, ok := rawSig.(*ui.Signal[string]); ok && sig != nil {
							sig.Set("")
						}
					}
				}
			}
		}

		for i, qa := range node.QuickAdd {
			ph := qa.Placeholder
			if ph == "" {
				ph = qa.Field
			}
			grow := float32(1)
			if i == 0 {
				grow = 2
			}
			TextField(ctx, key+":"+qa.Field, FieldBind{
				Placeholder: ph,
				Label:       "Quick add " + qa.Field,
				Grow:        grow,
				OnSubmit:    func(string) { submit() },
			})
		}
		ActionButton(ctx, key+":submit", ActionBind{
			Label:   "+",
			Variant: "primary",
			Compact: true,
			OnClick: submit,
		})
	})
}

func renderDeclarativeRecordList(ctx *Context, key string, node NodeSpec) {
	lk := ctx.LiveLook()
	allRecs := loadDeclarativeRecords(ctx, node.Collection)
	activeFilter := 0
	if node.StateKey != "" {
		activeFilter = ctx.StateBag.GetInt(node.StateKey)
	}
	var recs []pbhost.Record
	for _, r := range allRecs {
		if node.FilterField != "" && activeFilter > 0 && activeFilter < len(node.Options) {
			if fmt.Sprint(r.Data[node.FilterField]) != node.Options[activeFilter] {
				continue
			}
		}
		recs = append(recs, r)
		if node.MaxRows > 0 && len(recs) >= node.MaxRows {
			break
		}
	}

	if len(recs) == 0 {
		kit.EmptyState(ctx.Tr("暂无记录。", "No items yet."))
		return
	}

	pb, colName := resolveDeclarativeCollection(ctx, node.Collection)
	ui.Column().Key("reclist:" + key).Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
		for _, rec := range recs {
			rec := rec
			title := firstRecordTitle(rec.Data, node.TitleField)
			sub := ""
			if node.SubtitleField != "" && rec.Data[node.SubtitleField] != nil {
				sub = fmt.Sprint(rec.Data[node.SubtitleField])
			}
			badge := ""
			if node.BadgeField != "" && rec.Data[node.BadgeField] != nil {
				badge = fmt.Sprint(rec.Data[node.BadgeField])
			}
			valTxt := ""
			if node.ValueField != "" && rec.Data[node.ValueField] != nil {
				valTxt = node.ValuePrefix + formatRecordVal(rec.Data[node.ValueField])
			}

			row := ui.Row().Key("rec:" + rec.ID).Style(
				style.Width(style.Fill), style.Gap(8), style.Padding(8, 10),
				style.Radius(lk.RInner), style.Background(lk.TonalBg),
				style.Align(style.Center),
				style.Hover(style.Background(lk.RowHover.Over(lk.TonalBg))),
			)
			row.Children(func() {
				if node.CheckField != "" && pb != nil {
					done := plugindsl.AsBool(rec.Data[node.CheckField])
					Toggle(ctx.Child(), "ck:"+rec.ID, StateBind[bool]{
						Get: func() bool { return done },
						Set: func(next bool) {
							_, _ = pb.Update(context.Background(), colName, rec.ID, map[string]any{node.CheckField: next})
						},
					}, ActionBind{
						Params: map[string]string{"record": rec.ID},
					})
				}
				body := ui.Column().Key("recb:" + rec.ID).Style(style.Grow(1), style.MinWidth(0), style.Gap(2), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(title)
				body.Children(func() {
					ui.Text(title).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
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
				})
				if ctx.OnSelectRecord != nil {
					body.OnClick(func() {
						ctx.OnSelectRecord(colName, rec.ID)
					})
				}
				if valTxt != "" {
					ui.Text(valTxt).Style(
						style.Font(theme.Display), style.FontSize(lk.Type.Body+0.5), style.FontWeight(650),
						style.FontFeatures("tnum"), style.TextColor(theme.Ink), style.SingleLine(true),
					)
				}
			})
		}
	})
}

func renderDeclarativeSplash(ctx *Context, key string, node NodeSpec) {
	lk := ctx.LiveLook()
	count := 0
	if node.Collection != "" {
		count = len(loadDeclarativeRecords(ctx, node.Collection))
	}
	ui.Column().Key("splash:" + key).Style(
		style.Width(style.Fill), style.Padding(16, 14), style.Gap(12),
		style.Radius(lk.ROuter), style.Background(lk.TonalBg),
	).Children(func() {
		if node.Kicker != "" {
			kit.SectionLabel(node.Kicker)
		}
		if node.Headline != "" {
			ui.Text(node.Headline).Style(style.Font(theme.Display), style.FontSize(lk.Type.Display), style.FontWeight(750), style.TextColor(theme.Ink))
		}
		if node.Subtitle != "" {
			ui.Text(node.Subtitle).Style(style.FontSize(lk.Type.Body), style.TextColor(theme.Ink2))
		}
		if node.Collection != "" {
			kit.SeedPill(fmt.Sprintf("%d ITEMS", count), lk.Identity)
		}
		ActionButton(ctx.Child(), key+":cta", ActionBind{
			Label:   node.Label,
			Variant: "primary",
			OnClick: func() {
				if ctx.OnNavigateView != nil && node.TargetView != "" {
					ctx.OnNavigateView(node.TargetView, node.Params)
				}
			},
		})
		if len(node.QuickLinks) > 0 {
			ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
				for i, ql := range node.QuickLinks {
					ql := ql
					ActionButton(ctx.Child(), fmt.Sprintf("%s:ql:%d", key, i), ActionBind{
						Label:   ql.Label,
						Variant: "ghost",
						Compact: true,
						OnClick: func() {
							if ctx.OnNavigateView != nil && ql.TargetView != "" {
								ctx.OnNavigateView(ql.TargetView, ql.Params)
							}
						},
					})
				}
			})
		}
	})
}

func firstRecordTitle(data map[string]any, titleField string) string {
	if titleField != "" && data[titleField] != nil {
		if s := strings.TrimSpace(fmt.Sprint(data[titleField])); s != "" {
			return s
		}
	}
	for _, v := range data {
		if v != nil {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
				return s
			}
		}
	}
	return "Record"
}

func formatRecordVal(v any) string {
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
