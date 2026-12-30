package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/modelbroker"
	"agentlite/internal/theme"
)

type consoleCalUIState struct {
	topTab          string // "calendar" | "tasks" | "meetings"
	sidebarCollapse bool

	// Category filter checkboxes
	catEnabled map[string]bool

	// Right inspector & rich event form state
	tgScroll        *ui.ScrollState
	tgScrolledInit  bool
	selectedEventID string
	inspectorMode   string // "" | "view" | "edit" | "new"
	formEndDate     string
	formEndTime     string
	formAllDay      bool
	formCompleted   bool
	formReminders   []int
	formLocation    string
	formNotes       string
	armedEventDelID string

	// Tasks center tab state
	taskFilter    string // "open" | "today" | "high" | "done"
	quickTaskText string
	quickTaskDue  string
	quickTaskPrio string // "high" | "medium" | "low"

	// Meetings workspace tab state (cloud/streaming ASR — zero local model!)
	selectedMeetingID string
	mtgSubTab         string // "minutes" | "transcript"
	audioPathOpen     bool
	audioPathDraft    string
	manualSegDraft    string
	qaInputDraft      string
	qaBusy            bool
	minutesBusy       bool
	uploadBusy        bool
	armedMtgDelID     string

	// Optional live segmented audio recorder (uses system ffmpeg 10s slices -> Streaming ASR)
	recMu         sync.Mutex
	recActive     bool
	recMeetingID  string
	recStartedAt  time.Time
	recChunksSent int
	recCancel     context.CancelFunc
	recTmpDir     string
}

var (
	consoleCalUIMu     sync.Mutex
	consoleCalUIStates = map[*Shell]*consoleCalUIState{}
)

var calendarRemindPresets = []int{0, 15, 30, 60, 1440, 4320}

func calWorkspaceUI(s *Shell) *consoleCalUIState {
	consoleCalUIMu.Lock()
	st, ok := consoleCalUIStates[s]
	consoleCalUIMu.Unlock()
	if ok {
		return st
	}
	consoleCalUIMu.Lock()
	defer consoleCalUIMu.Unlock()
	if st, ok = consoleCalUIStates[s]; ok {
		return st
	}
	st = &consoleCalUIState{
		topTab: "calendar",
		catEnabled: map[string]bool{
			"meeting":   true,
			"deadline":  true,
			"milestone": true,
			"focus":     true,
			"personal":  true,
			"todo":      true,
		},
		formReminders: []int{30, 0},
		taskFilter:    "open",
		quickTaskPrio: "medium",
		mtgSubTab:     "minutes",
	}
	consoleCalUIStates[s] = st
	return st
}

func (s *Shell) calendarCategoryMeta(cat string) (label string, pal theme.SeedPalette) {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "deadline":
		return s.tr("截止", "Deadline"), theme.Seed(theme.SeedRose)
	case "milestone", "hearing":
		return s.tr("里程碑", "Milestone"), theme.Seed(theme.SeedOchre)
	case "focus":
		return s.tr("专注", "Focus"), theme.Seed(theme.SeedMoss)
	case "personal":
		return s.tr("个人", "Personal"), theme.Seed(theme.SeedTerracotta)
	case "todo", "task":
		return s.tr("待办", "Todo"), theme.Seed(theme.SeedTeal)
	default:
		return s.tr("会议", "Meeting"), theme.Seed(theme.SeedIris)
	}
}

func (s *Shell) calendarRemindChipLabel(mins int) string {
	switch mins {
	case 0:
		return s.tr("准点提醒", "On time")
	case 15:
		return s.tr("提前 15 分钟", "15m before")
	case 30:
		return s.tr("提前 30 分钟", "30m before")
	case 60:
		return s.tr("提前 1 小时", "1h before")
	case 1440:
		return s.tr("提前 1 天", "1d before")
	case 4320:
		return s.tr("提前 3 天", "3d before")
	default:
		return fmt.Sprintf(s.tr("提前 %d 分钟", "%dm before"), mins)
	}
}

func formatEventDurationText(s *Shell, st, en time.Time) string {
	if !en.After(st) {
		return ""
	}
	mins := int(en.Sub(st).Minutes() + 0.5)
	h, m := mins/60, mins%60
	if h > 0 && m > 0 {
		return fmt.Sprintf(s.tr("%d小时%d分", "%dh %dm"), h, m)
	}
	if h > 0 {
		return fmt.Sprintf(s.tr("%d小时", "%dh"), h)
	}
	return fmt.Sprintf(s.tr("%d分钟", "%dm"), m)
}

func startOfLocalDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func mondayOfLocalWeek(t time.Time) time.Time {
	d := startOfLocalDay(t)
	wd := (int(d.Weekday()) + 6) % 7 // Mon=0..Sun=6
	return d.AddDate(0, 0, -wd)
}

func (s *Shell) openNewCalendarEventInspector(ve *viewsExtState, cu *consoleCalUIState, day time.Time, hour int, allDay bool) {
	cu.topTab = "calendar"
	cu.selectedEventID = ""
	cu.inspectorMode = "new"
	ve.calAddOpen = true
	if ve.calCat == "" {
		ve.calCat = "meeting"
	}
	st := time.Date(day.Year(), day.Month(), day.Day(), hour, 0, 0, 0, day.Location())
	en := st.Add(time.Hour)
	ve.calDate = st.Format("2006-01-02")
	ve.calTime = st.Format("15:04")
	cu.formEndDate = en.Format("2006-01-02")
	cu.formEndTime = en.Format("15:04")
	cu.formAllDay = allDay
	cu.formCompleted = false
	cu.formReminders = []int{30, 0}
	s.setStr("console:cal:title", &ve.calTitle, "")
	s.setStr("console:cal:date", &ve.calDate, ve.calDate)
	s.setStr("console:cal:time", &ve.calTime, ve.calTime)
	s.setStr("console:cal:enddate", &cu.formEndDate, cu.formEndDate)
	s.setStr("console:cal:endtime", &cu.formEndTime, cu.formEndTime)
	s.setStr("console:cal:loc", &cu.formLocation, "")
	s.setStr("console:cal:notes", &cu.formNotes, "")
	s.invalidate()
}

func (s *Shell) openViewCalendarEventInspector(cu *consoleCalUIState, ev apps.CalendarEvent) {
	cu.selectedEventID = ev.ID
	cu.inspectorMode = "view"
	cu.armedEventDelID = ""
	s.invalidate()
}

func (s *Shell) openEditCalendarEventInspector(ve *viewsExtState, cu *consoleCalUIState, ev apps.CalendarEvent) {
	cu.selectedEventID = ev.ID
	cu.inspectorMode = "edit"
	ve.calAddOpen = false
	ve.calCat = ev.Category
	if ve.calCat == "" {
		ve.calCat = "meeting"
	}
	cu.formAllDay = ev.AllDay
	cu.formCompleted = ev.Completed
	if len(ev.RemindBeforeMins) > 0 {
		cu.formReminders = slices.Clone(ev.RemindBeforeMins)
	} else {
		cu.formReminders = nil
	}
	ve.calDate = ev.StartAt.Format("2006-01-02")
	ve.calTime = ev.StartAt.Format("15:04")
	cu.formEndDate = ev.EndAt.Format("2006-01-02")
	cu.formEndTime = ev.EndAt.Format("15:04")
	s.setStr("console:cal:title", &ve.calTitle, ev.Title)
	s.setStr("console:cal:date", &ve.calDate, ve.calDate)
	s.setStr("console:cal:time", &ve.calTime, ve.calTime)
	s.setStr("console:cal:enddate", &cu.formEndDate, cu.formEndDate)
	s.setStr("console:cal:endtime", &cu.formEndTime, cu.formEndTime)
	s.setStr("console:cal:loc", &cu.formLocation, ev.Location)
	s.setStr("console:cal:notes", &cu.formNotes, ev.Notes)
	s.invalidate()
}

// consoleCalendarView renders the upgraded LanOffice-crafted 「日程 · 待办 · 会议纪要」
// workspace in Board/Console mode, backed by Data.Calendar, Data.Todos, Data.Reminders,
// and cloud-ASR Data.Meetings (zero local offline speech model).
func (s *Shell) consoleCalendarView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	cu := calWorkspaceUI(s)

	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	if ve.calViewMode == "" {
		ve.calViewMode = "grid"
	}
	if ve.calMonth.IsZero() {
		ve.calMonth = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	}
	if ve.calSelectedDay == "" {
		ve.calSelectedDay = now.Format("2006-01-02")
	}
	if ve.calDate == "" {
		ve.calDate = now.Format("2006-01-02")
	}
	if ve.calTime == "" {
		ve.calTime = now.Add(time.Hour).Format("15:00")
	}
	if ve.calCat == "" {
		ve.calCat = "meeting"
	}
	if cu.topTab == "" {
		cu.topTab = "calendar"
	}

	var allEvents []apps.CalendarEvent
	var openTodos []apps.Todo
	var allTodos []apps.Todo
	var meetings []apps.MeetingRecord
	if s.data != nil {
		if s.data.Calendar != nil {
			allEvents = s.data.Calendar.List()
		}
		if s.data.Todos != nil {
			openTodos = s.data.Todos.List(apps.FilterOpen)
			allTodos = s.data.Todos.List(apps.FilterAll)
		}
		if s.data.Meetings != nil {
			meetings = s.data.Meetings.List()
		}
	}

	conflicts := apps.DetectCalendarConflicts(allEvents)
	conflictIDs := make(map[string]bool, len(conflicts)*2)
	conflictDays := make(map[string]bool, len(conflicts))
	for _, cf := range conflicts {
		conflictIDs[cf.EventA.ID] = true
		conflictIDs[cf.EventB.ID] = true
		conflictDays[cf.EventA.StartAt.Format("2006-01-02")] = true
		conflictDays[cf.EventB.StartAt.Format("2006-01-02")] = true
	}

	// Keep externalve.calAddOpen synchronized with inspector form
	if ve.calAddOpen && cu.inspectorMode == "" {
		cu.inspectorMode = "new"
		if cu.formEndDate == "" {
			cu.formEndDate = ve.calDate
		}
		if cu.formEndTime == "" {
			cu.formEndTime = now.Add(2 * time.Hour).Format("15:00")
		}
	}

	selDate, err := time.ParseInLocation("2006-01-02", ve.calSelectedDay, now.Location())
	if err != nil {
		selDate = startOfLocalDay(now)
	}

	if s.isCompactCalendarCard() {
		s.renderCompactCalendar(ve, cu, compactCalendarData{
			events: allEvents, todos: allTodos, meetings: meetings,
			conflicts: conflicts, conflictIDs: conflictIDs,
		}, selDate, now)
		return
	}

	s.consolePage("c-cal", s.tr("日程", "Schedule"),
		s.tr("统一管理日程排期、待办清单与云端语音会议纪要，自动联动提前提醒与冲突提示。", "Unified schedule, tasks, advance reminders, overlap alerts, and cloud-ASR meeting minutes."),
		func() {
			// Top Workspace Segmented Tabs: 日程日历 | 待办清单 | 会议纪要
			ui.Row().Key("cal-top-tabs").Style(
				style.Padding(3), style.Radius(10), style.Gap(2),
				style.Background(theme.SurfaceContainer), style.NoShrink(true),
			).Children(func() {
				topTabBtn := func(id, lbl string, cnt int, isRec bool) {
					act := cu.topTab == id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(550)
					if act {
						bg, fg, fw = theme.Surface, theme.Ink, style.Weight(650)
					}
					ui.Row().Key("cal-top-"+id).Style(
						style.Height(28), style.Padding(0, 11), style.Radius(7.5), style.Gap(5), style.Align(style.Center),
						style.Background(bg), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						if isRec {
							ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(theme.ErrFg))
						}
						ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
						if cnt > 0 {
							ui.Box().Style(
								style.Padding(1, 5), style.Radius(999),
								style.Background(accent.Container),
							).Children(func() {
								ui.Text(fmt.Sprint(cnt)).Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(accent.OnContainer))
							})
						}
					}).OnClick(func() {
						cu.topTab = id
						s.invalidate()
					})
				}
				topTabBtn("calendar", s.tr("日程日历", "Calendar"), 0, false)
				topTabBtn("tasks", s.tr("待办清单", "Tasks"), len(openTodos), false)
				topTabBtn("meetings", s.tr("会议纪要", "Minutes"), len(meetings), cu.isRecording())
			})

			switch cu.topTab {
			case "tasks":
				s.consolePrimaryBtn("cal-new-task-top", s.tr("+ 新建待办", "+ New Task"), func() {
					s.setStr("console:cal:qt", &cu.quickTaskText, "")
					s.invalidate()
				})
			case "meetings":
				if cu.isRecording() {
					s.consolePrimaryBtn("cal-stop-rec-top", s.tr("结束录音并生成纪要", "Stop & Summarize"), func() {
						s.finishLiveMeetingRecording(cu)
					})
				} else {
					s.consolePrimaryBtn("cal-start-rec-top", s.tr("开始会议录音", "Record Meeting"), func() {
						s.startLiveMeetingRecording(cu)
					})
				}
			default:
				s.consolePrimaryBtn("cal-new-btn", s.tr("+ 新建日程", "+ New Event"), func() {
					s.openNewCalendarEventInspector(ve, cu, selDate, max(9, now.Add(time.Hour).Hour()), false)
				})
			}
		},
		func() {
			if cu.topTab == "tasks" {
				s.renderConsoleCalendarTasksTab(cu, allTodos, now)
				return
			}
			if cu.topTab == "meetings" {
				s.renderConsoleCalendarMeetingsTab(cu, meetings, now)
				return
			}

			// Filter events by enabled category checkboxes
			filteredEvents := make([]apps.CalendarEvent, 0, len(allEvents))
			catCounts := map[string]int{}
			for _, ev := range allEvents {
				cat := strings.ToLower(strings.TrimSpace(ev.Category))
				if cat == "" {
					cat = "meeting"
				}
				if cat == "hearing" {
					cat = "milestone"
				}
				catCounts[cat]++
				if cu.catEnabled[cat] != false {
					filteredEvents = append(filteredEvents, ev)
				}
			}
			datedTodoCount := 0
			for _, td := range allTodos {
				if td.Due != nil || td.StartAt != nil {
					datedTodoCount++
				}
			}
			catCounts["todo"] = datedTodoCount

			// View Switcher Toolbar (LanOffice Toolbar: Sidebar toggle + Today + < > + Range Title + 5 View Modes)
			s.renderConsoleCalendarToolbar(ve, cu, selDate, now)

			// Main Two/Three-Column Workspace: [Left Mini-Cal & Conflict Sidebar] + [Main Stage] + [Right Detail/Edit Inspector]
			ui.Row().Key("cal-workspace-body").Style(
				style.Width(style.Fill), style.Gap(14), style.Align(style.Start),
			).Children(func() {
				if !cu.sidebarCollapse {
					s.renderConsoleCalendarSidebar(ve, cu, allEvents, openTodos, conflicts, conflictDays, catCounts, selDate, now)
				}

				// Center Calendar Stage
				ui.Column().Key("cal-center-stage").Style(
					style.Grow(1), style.MinWidth(0), style.Gap(12),
				).Children(func() {
					switch ve.calViewMode {
					case "week":
						ws := mondayOfLocalWeek(selDate)
						days := make([]time.Time, 7)
						for i := 0; i < 7; i++ {
							days[i] = ws.AddDate(0, 0, i)
						}
						s.renderConsoleCalendarTimeGrid(ve, cu, filteredEvents, allTodos, conflictIDs, days, now)
					case "day_grid":
						s.renderConsoleCalendarTimeGrid(ve, cu, filteredEvents, allTodos, conflictIDs, []time.Time{selDate}, now)
					case "day":
						s.renderConsoleCalendarGroupedAgenda(ve, cu, filteredEvents, allTodos, conflictIDs, now)
					case "list":
						s.renderConsoleCalendarFlatList(ve, cu, filteredEvents, conflictIDs, now)
					default: // "grid" (Polished LanOffice Monthly Grid + Selected Day Strip)
						s.renderConsoleCalendarMonthStage(ve, cu, filteredEvents, allTodos, conflictIDs, conflictDays, selDate, now)
					}
				})

				// Right Inspector (左右开): a new event's form opens beside the
				// calendar, where an event's details and its edit form open. The
				// stage is never pushed down.
				if ve.calAddOpen || cu.inspectorMode == "new" {
					s.renderConsoleCalendarNewInspector(ve, cu, now)
				} else if cu.selectedEventID != "" && (cu.inspectorMode == "view" || cu.inspectorMode == "edit") {
					var selEv *apps.CalendarEvent
					for i := range allEvents {
						if allEvents[i].ID == cu.selectedEventID {
							selEv = &allEvents[i]
							break
						}
					}
					if selEv == nil {
						cu.selectedEventID = ""
						cu.inspectorMode = ""
					} else {
						s.renderConsoleCalendarInspector(ve, cu, *selEv, conflicts, now, false)
					}
				}
			})
		},
	)
}

// ---------- compact phone shell (cards narrower than 720px) ----------

func (s *Shell) isCompactCalendarCard() bool {
	return s.isCompactCardViewport() && s.currentSurfaceLiveWidth(0) < 720
}

type compactCalendarData struct {
	events      []apps.CalendarEvent
	todos       []apps.Todo
	meetings    []apps.MeetingRecord
	conflicts   []apps.CalendarConflict
	conflictIDs map[string]bool
}

// renderCompactCalendar is the smartphone calendar: a tab strip, then the week
// strip with one day's agenda, or the milestones, tasks or meetings. The day
// and the tab belong to the card.
func (s *Shell) renderCompactCalendar(ve *viewsExtState, cu *consoleCalUIState, data compactCalendarData, boardDay, now time.Time) {
	sc := s.captureSpatialScope()
	boardMode := "agenda"
	if cu.topTab == "tasks" || cu.topTab == "meetings" {
		boardMode = cu.topTab
	}
	mode := sc.get("cal.mode", boardMode)
	day, err := time.ParseInLocation("2006-01-02", sc.get("cal.day", boardDay.Format("2006-01-02")), now.Location())
	if err != nil {
		day = startOfLocalDay(now)
	}

	ui.Column().Key("calc-root").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0), style.Gap(8),
	).Children(func() {
		sgTabStrip("calc-tabs", []sgTab{
			{ID: "agenda", Label: s.tr("日程", "Agenda")},
			{ID: "milestones", Label: s.tr("里程碑", "Milestones")},
			{ID: "tasks", Label: s.tr("待办", "Tasks")},
			{ID: "meetings", Label: s.tr("纪要", "Minutes")},
		}, mode, true, func(id string) { sc.set("cal.mode", id) }).Style(style.NoShrink(true))
		if mode == "agenda" {
			s.renderCompactCalendarWeek(ve, cu, sc, data, day, now)
		}
		ui.ScrollView().Key("calc-scroll-"+mode).TrackScroll(s.consoleScrollState(sc.scrollKey("calc:"+mode))).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(2, 0, 16, 0)).Children(func() {
				switch mode {
				case "tasks":
					s.renderConsoleCalendarTasksTab(cu, data.todos, now)
				case "meetings":
					s.renderConsoleCalendarMeetingsTab(cu, data.meetings, now)
				case "milestones":
					s.renderCompactCalendarMilestones(ve, cu, data, now)
				default:
					s.renderCompactCalendarAgenda(cu, data, day, now)
				}
			})
		})
	})

	// The Board's form and inspector, as a dialog over the card.
	if ve.calAddOpen || cu.inspectorMode == "new" {
		s.renderConsoleCalendarNewInspector(ve, cu, now)
		return
	}
	if cu.selectedEventID == "" || (cu.inspectorMode != "view" && cu.inspectorMode != "edit") {
		return
	}
	for _, ev := range data.events {
		if ev.ID != cu.selectedEventID {
			continue
		}
		s.consoleModalDialog("calc-event-dialog", ev.Title, "", 460, func() {
			cu.selectedEventID = ""
			cu.inspectorMode = ""
			s.invalidate()
		}, func() {
			s.renderConsoleCalendarInspector(ve, cu, ev, data.conflicts, now, true)
		})
		return
	}
}

// calendarEventOnDay reports whether ev touches the local day starting at day.
func calendarEventOnDay(ev apps.CalendarEvent, day time.Time) bool {
	next := day.AddDate(0, 0, 1)
	return ev.StartAt.Before(next) && (ev.EndAt.After(day) || !ev.StartAt.Before(day))
}

func calendarTodoOnDay(td apps.Todo, day time.Time) bool {
	return td.Due != nil && !td.Due.Before(day) && td.Due.Before(day.AddDate(0, 0, 1))
}

// renderCompactCalendarWeek renders the month header and the 7-day strip with
// up to three event dots under each day.
func (s *Shell) renderCompactCalendarWeek(ve *viewsExtState, cu *consoleCalUIState, sc spatialScope, data compactCalendarData, day, now time.Time) {
	accent := s.consoleAccent()
	goTo := func(d time.Time) { sc.set("cal.day", d.Format("2006-01-02")) }
	title := day.Format("January 2006")
	letters := []string{"M", "T", "W", "T", "F", "S", "S"}
	if s.isZH() {
		title = fmt.Sprintf("%d 年 %d 月", day.Year(), int(day.Month()))
		letters = []string{"一", "二", "三", "四", "五", "六", "日"}
	}
	ui.Row().Key("calc-head").Style(
		style.Width(style.Fill), style.Gap(4), style.Align(style.Center), style.NoShrink(true),
	).Children(func() {
		ui.Text(title).Style(
			style.FontSize(15), style.FontWeight(650), style.TextColor(theme.Ink),
			style.Grow(1), style.MinWidth(0), style.SingleLine(true),
		)
		nav := iconStyle{size: 28, iconPx: 14, fg: theme.Ink2, hover: theme.SurfaceHigh}
		iconBtn("calc-prev", s.tr("上一周", "Previous week"), iconBack, nav).OnClick(func() { goTo(day.AddDate(0, 0, -7)) })
		s.consoleGhostBtn("calc-today", s.tr("今天", "Today"), func() { goTo(now) })
		iconBtn("calc-next", s.tr("下一周", "Next week"), iconNext, nav).OnClick(func() { goTo(day.AddDate(0, 0, 7)) })
		s.consoleTintedBtn("calc-new", s.tr("+ 新建", "+ New"), func() {
			s.openNewCalendarEventInspector(ve, cu, day, 9, false)
		})
	})

	monday := mondayOfLocalWeek(day)
	todayKey, dayKey := now.Format("2006-01-02"), day.Format("2006-01-02")
	ui.Row().Key("calc-week").Style(style.Width(style.Fill), style.Gap(2), style.NoShrink(true)).Children(func() {
		for i := 0; i < 7; i++ {
			d := monday.AddDate(0, 0, i)
			key := d.Format("2006-01-02")
			var dots []style.Color
			for _, ev := range data.events {
				if len(dots) < 3 && calendarEventOnDay(ev, d) {
					_, pal := s.calendarCategoryMeta(ev.Category)
					dots = append(dots, pal.Primary)
				}
			}
			for _, td := range data.todos {
				if len(dots) < 3 && !td.Done && calendarTodoOnDay(td, d) {
					_, pal := s.calendarCategoryMeta("todo")
					dots = append(dots, pal.Primary)
				}
			}
			bg, fg, fw := style.Transparent, theme.Ink, style.Weight(500)
			if key == todayKey {
				fg, fw = accent.Primary, style.Weight(700)
			}
			if key == dayKey {
				bg, fg, fw = accent.Primary, accent.OnPrimary, style.Weight(700)
			}
			ui.Column().Key("calc-day-"+key).Style(
				style.Grow(1), style.Basis(0), style.MinWidth(0), style.Padding(4, 0), style.Gap(3), style.Radius(10),
				style.Align(style.Center), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(key).Children(func() {
				ui.Text(letters[i]).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
				ui.Box().Style(
					style.Width(30), style.Height(30), style.Radius(15), style.Background(bg),
					style.Align(style.Center), style.Justify(style.Center),
				).Children(func() {
					ui.Text(fmt.Sprint(d.Day())).Style(style.FontSize(13.5), style.FontWeight(fw), style.TextColor(fg))
				})
				ui.Row().Style(style.Height(5), style.Gap(2), style.Align(style.Center)).Children(func() {
					for _, c := range dots {
						ui.Box().Style(style.Width(4), style.Height(4), style.Radius(2), style.Background(c))
					}
				})
			}).OnClick(func() { goTo(d) })
		}
	})
}

func (s *Shell) renderCompactCalendarAgenda(cu *consoleCalUIState, data compactCalendarData, day, now time.Time) {
	var evs []apps.CalendarEvent
	for _, ev := range data.events {
		if calendarEventOnDay(ev, day) {
			evs = append(evs, ev)
		}
	}
	sort.SliceStable(evs, func(i, j int) bool {
		if evs[i].AllDay != evs[j].AllDay {
			return evs[i].AllDay
		}
		return evs[i].StartAt.Before(evs[j].StartAt)
	})
	n := len(evs)
	for _, ev := range evs {
		when := ev.StartAt.Format("15:04") + "\n" + ev.EndAt.Format("15:04")
		if ev.AllDay {
			when = s.tr("全天", "All day")
		}
		s.compactCalendarEventRow(cu, ev, when, data.conflictIDs[ev.ID])
	}
	for _, td := range data.todos {
		if calendarTodoOnDay(td, day) {
			n++
			s.renderLanOfficeAgendaTodoRow(td, now)
		}
	}
	if n == 0 {
		emptyState(s.tr("这一天没有安排。", "Nothing scheduled this day."))
	}
}

// compactCalendarEventRow is one tappable event. A tap opens its details.
func (s *Shell) compactCalendarEventRow(cu *consoleCalUIState, ev apps.CalendarEvent, when string, conflict bool) {
	label, pal := s.calendarCategoryMeta(ev.Category)
	ui.Row().Key("calc-ev-"+ev.ID).Style(
		style.Width(style.Fill), style.Padding(9, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(ev.Title).Children(func() {
		ui.Text(when).Style(
			style.Width(46), style.Font(mono), style.FontSize(11.5), style.LineHeight(1.4),
			style.TextColor(theme.Ink2), style.NoShrink(true),
		)
		ui.Box().Style(style.Width(3.5), style.Height(30), style.Radius(2), style.Background(pal.Primary), style.NoShrink(true))
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			titleSt := style.Of(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
			if ev.Completed {
				titleSt = style.Of(titleSt, style.TextColor(theme.Ink3), style.Strikethrough(true))
			}
			ui.Text(ev.Title).Style(titleSt)
			meta := label
			if loc := strings.TrimSpace(ev.Location); loc != "" {
				meta += " · " + loc
			}
			ui.Text(meta).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
		})
		if conflict {
			s.consolePill(s.tr("冲突", "Overlap"), theme.ErrBg, theme.ErrFg)
		}
	}).OnClick(func() { s.openViewCalendarEventInspector(cu, ev) })
}

// renderCompactCalendarMilestones lists milestones, deadlines and dated tasks
// as 已逾期 / 本周 / 后续计划, where the Board draws a Gantt grid.
func (s *Shell) renderCompactCalendarMilestones(ve *viewsExtState, cu *consoleCalUIState, data compactCalendarData, now time.Time) {
	type entry struct {
		at   time.Time
		ev   *apps.CalendarEvent
		todo *apps.Todo
	}
	today := startOfLocalDay(now)
	nextWeek := mondayOfLocalWeek(now).AddDate(0, 0, 7)
	var overdue, week, later []entry
	add := func(e entry, done, late bool) {
		switch {
		case late:
			overdue = append(overdue, e)
		case e.at.Before(today):
			// Finished before today: nothing left to plan.
		case !e.at.Before(nextWeek):
			if !done {
				later = append(later, e)
			}
		default:
			week = append(week, e)
		}
	}
	for i := range data.events {
		ev := &data.events[i]
		switch strings.ToLower(strings.TrimSpace(ev.Category)) {
		case "deadline", "milestone", "hearing":
		default:
			continue
		}
		at := ev.EndAt
		if at.Before(ev.StartAt) {
			at = ev.StartAt
		}
		late := at.Before(now)
		if ev.AllDay {
			// An all-day event may end at the next midnight.
			at = ev.StartAt
			if last := ev.EndAt.Add(-time.Second); last.After(at) {
				at = last
			}
			late = at.Before(today)
		}
		add(entry{at: at, ev: ev}, ev.Completed, late && !ev.Completed)
	}
	for i := range data.todos {
		if td := &data.todos[i]; td.Due != nil {
			add(entry{at: *td.Due, todo: td}, td.Done, td.Overdue(now))
		}
	}

	section := func(key, title string, items []entry, fg style.Color) {
		if len(items) == 0 {
			return
		}
		sort.SliceStable(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
		ui.Text(fmt.Sprintf("%s (%d)", title, len(items))).Key("calc-ms-" + key).Style(
			style.FontSize(12), style.FontWeight(650), style.TextColor(fg), style.Padding(6, 2, 0, 2),
		)
		for _, e := range items {
			if e.todo != nil {
				s.renderLanOfficeAgendaTodoRow(*e.todo, now)
				continue
			}
			s.compactCalendarEventRow(cu, *e.ev, e.at.Format("01-02"), false)
		}
	}
	section("overdue", s.tr("已逾期", "Overdue"), overdue, theme.ErrFg)
	section("week", s.tr("本周", "This week"), week, theme.Ink)
	section("later", s.tr("后续计划", "Later"), later, theme.Ink2)
	if len(overdue)+len(week)+len(later) == 0 {
		emptyState(s.tr("还没有里程碑或带日期的待办。", "No milestones or dated tasks yet."))
	}
	s.consoleGhostBtn("calc-ms-new", s.tr("+ 新建里程碑", "+ New milestone"), func() {
		ve.calCat = "milestone"
		s.openNewCalendarEventInspector(ve, cu, today, 9, true)
	})
}

func (s *Shell) renderConsoleCalendarToolbar(ve *viewsExtState, cu *consoleCalUIState, selDate, now time.Time) {
	todayKey := now.Format("2006-01-02")

	rangeTitle := fmt.Sprintf(s.tr("%d 年 %d 月", "%s %d"), ve.calMonth.Year(), int(ve.calMonth.Month()))
	if !s.isZH() {
		rangeTitle = ve.calMonth.Format("January 2006")
	}
	switch ve.calViewMode {
	case "week":
		ws := mondayOfLocalWeek(selDate)
		we := ws.AddDate(0, 0, 6)
		if s.isZH() {
			rangeTitle = fmt.Sprintf("%d月%d日 – %d月%d日", int(ws.Month()), ws.Day(), int(we.Month()), we.Day())
		} else {
			rangeTitle = fmt.Sprintf("%s – %s", ws.Format("Jan 2"), we.Format("Jan 2, 2006"))
		}
	case "day_grid":
		wds := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
		if s.isZH() {
			rangeTitle = fmt.Sprintf("%d年%d月%d日 %s", selDate.Year(), int(selDate.Month()), selDate.Day(), wds[selDate.Weekday()])
		} else {
			rangeTitle = selDate.Format("Mon, Jan 2, 2006")
		}
	}

	stepPeriod := func(dir int) {
		switch ve.calViewMode {
		case "week":
			next := selDate.AddDate(0, 0, dir*7)
			ve.calSelectedDay = next.Format("2006-01-02")
			ve.calMonth = time.Date(next.Year(), next.Month(), 1, 0, 0, 0, 0, now.Location())
		case "day_grid":
			next := selDate.AddDate(0, 0, dir)
			ve.calSelectedDay = next.Format("2006-01-02")
			ve.calMonth = time.Date(next.Year(), next.Month(), 1, 0, 0, 0, 0, now.Location())
		default:
			firstDay := time.Date(ve.calMonth.Year(), ve.calMonth.Month(), 1, 0, 0, 0, 0, now.Location())
			ve.calMonth = firstDay.AddDate(0, dir, 0)
		}
		s.invalidate()
	}

	ui.Row().Key("cal-main-toolbar").Style(
		style.Width(style.Fill), style.Padding(10, 14), style.Radius(14),
		style.Align(style.Center), style.Gap(8), style.Wrap(true),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		sideIcon := lucide.PanelLeftClose()
		if cu.sidebarCollapse {
			sideIcon = lucide.PanelLeft()
		}
		ui.Box().Key("cal-toggle-side").Style(
			style.Width(30), style.Height(30), style.Radius(8),
			style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("切换侧栏", "Toggle sidebar")).Children(func() {
			ui.Icon(sideIcon).Style(style.FontSize(14), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
		}).OnClick(func() {
			cu.sidebarCollapse = !cu.sidebarCollapse
			s.invalidate()
		})

		s.consoleQuietBtn("cal-today", s.tr("今天", "Today"), func() {
			ve.calMonth = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
			ve.calSelectedDay = todayKey
			ve.calDate = todayKey
			s.setStr("console:cal:date", &ve.calDate, todayKey)
			s.invalidate()
		})

		s.consoleQuietBtn("cal-prev-m", "‹", func() { stepPeriod(-1) })
		s.consoleQuietBtn("cal-next-m", "›", func() { stepPeriod(1) })

		ui.Text(rangeTitle).Style(
			style.Font(theme.Display), style.FontSize(16), style.FontWeight(700),
			style.LetterSpacing(-0.2), style.TextColor(theme.Ink), style.Padding(0, 4),
		)

		ui.Spacer()

		// 5-way View Mode Switcher (preserving 日历视图 / 列表视图 / 按日分组 + adding LanOffice 周视图 / 日视图)
		calModes := []string{"grid", "week", "day_grid", "day", "list"}
		calIdx := 0
		for i, m := range calModes {
			if ve.calViewMode == m {
				calIdx = i
				break
			}
		}
		s.consoleSegmented("cal-vm-seg", []string{
			s.tr("日历视图", "Month"),
			s.tr("周视图", "Week"),
			s.tr("日视图", "Day"),
			s.tr("按日分组", "按日分组"),
			s.tr("列表视图", "List"),
		}, calIdx, func(i int) {
			ve.calViewMode = calModes[i]
			s.invalidate()
		})
	})
}

func (s *Shell) renderConsoleCalendarSidebar(
	ve *viewsExtState,
	cu *consoleCalUIState,
	allEvents []apps.CalendarEvent,
	openTodos []apps.Todo,
	conflicts []apps.CalendarConflict,
	conflictDays map[string]bool,
	catCounts map[string]int,
	selDate, now time.Time,
) {
	accent := s.consoleAccent()
	todayKey := now.Format("2006-01-02")
	firstDay := time.Date(ve.calMonth.Year(), ve.calMonth.Month(), 1, 0, 0, 0, 0, now.Location())
	offset := (int(firstDay.Weekday()) + 6) % 7
	gridStart := firstDay.AddDate(0, 0, -offset)
	selWeekStart := mondayOfLocalWeek(selDate)
	selWeekEnd := selWeekStart.AddDate(0, 0, 7)

	evDays := make(map[string]bool, len(allEvents))
	for _, ev := range allEvents {
		evDays[ev.StartAt.Format("2006-01-02")] = true
	}

	ui.Column().Key("cal-left-sidebar").Style(
		style.Width(240), style.NoShrink(true), style.Gap(12),
	).Children(func() {
		// 1. Mini Month Navigator Card
		ui.Column().Key("cal-mini-card").Style(
			style.Width(style.Fill), style.Padding(12), style.Radius(14), style.Gap(6),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
				ui.Text(fmt.Sprintf(s.tr("%d年 %d月", "%s %d"), firstDay.Year(), int(firstDay.Month()))).
					Style(style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1))
				s.consoleGhostBtn("cal-mini-prev", "‹", func() {
					ve.calMonth = firstDay.AddDate(0, -1, 0)
					s.invalidate()
				})
				s.consoleGhostBtn("cal-mini-next", "›", func() {
					ve.calMonth = firstDay.AddDate(0, 1, 0)
					s.invalidate()
				})
			})

			wds := []string{"一", "二", "三", "四", "五", "六", "日"}
			if !s.isZH() {
				wds = []string{"M", "T", "W", "T", "F", "S", "S"}
			}
			ui.Row().Style(style.Gap(2)).Children(func() {
				for _, w := range wds {
					ui.Box().Style(style.Grow(1), style.Height(18)).Children(func() {
						ui.Text(w).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
					})
				}
			})

			for r := 0; r < 6; r++ {
				wk := gridStart.AddDate(0, 0, r*7)
				if r == 5 && wk.Month() != firstDay.Month() {
					break
				}
				inSelWeek := ve.calViewMode == "week" && !wk.Before(selWeekStart) && wk.Before(selWeekEnd)
				rowBg := style.Transparent
				if inSelWeek {
					rowBg = theme.SurfaceContainer
				}
				ui.Row().Key(fmt.Sprintf("cal-mini-r-%d", r)).Style(
					style.Gap(2), style.Radius(8), style.Background(rowBg),
				).Children(func() {
					for c := 0; c < 7; c++ {
						dt := wk.AddDate(0, 0, c)
						dk := dt.Format("2006-01-02")
						inM := dt.Month() == firstDay.Month()
						isToday := dk == todayKey
						isSel := dk == ve.calSelectedDay

						bg := style.Transparent
						fg := theme.Ink
						fw := style.Weight(550)
						borderW := float32(0)
						borderC := style.Transparent
						if !inM {
							fg = theme.Ink3.Alpha(0.5)
						}
						if isToday {
							bg = accent.Primary
							fg = accent.OnPrimary
							fw = style.Weight(700)
						} else if isSel {
							borderW = 1.5
							borderC = accent.Primary
							fg = accent.Primary
							fw = style.Weight(700)
						}

						ui.Column().Key("cal-mini-d-"+dk).Style(
							style.Grow(1), style.Height(28), style.Radius(14),
							style.Align(style.Center), style.Justify(style.Center),
							style.Background(bg), style.BorderWidth(borderW), style.BorderColor(borderC),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(dk).Children(func() {
							ui.Text(fmt.Sprint(dt.Day())).Style(style.FontSize(11), style.FontWeight(fw), style.TextColor(fg))
							if evDays[dk] {
								dotCol := theme.Ink3
								if conflictDays[dk] {
									dotCol = theme.ErrFg
								} else if isToday {
									dotCol = accent.OnPrimary
								}
								ui.Box().Style(style.Width(3.5), style.Height(3.5), style.Radius(2), style.Background(dotCol))
							}
						}).OnClick(func() {
							ve.calSelectedDay = dk
							ve.calDate = dk
							s.setStr("console:cal:date", &ve.calDate, dk)
							s.invalidate()
						})
					}
				})
			}
		})

		// 2. LanOffice Visual Time-Overlap Conflict Box (user decides how to resolve)
		if len(conflicts) > 0 {
			ui.Column().Key("cal-conflict-callout").Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(13), style.Gap(6),
				style.Background(theme.ErrBg), style.BorderWidth(1), style.BorderColor(theme.ErrFg.Alpha(0.32)),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Text(s.tr("时间冲突提示", "Time Overlaps")).
						Style(style.FontSize(12), style.FontWeight(700), style.TextColor(theme.ErrFg), style.Grow(1))
					ui.Box().Style(
						style.Padding(1, 6), style.Radius(999), style.Background(theme.ErrFg),
					).Children(func() {
						ui.Text(fmt.Sprint(len(conflicts))).Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(theme.SurfaceLowest))
					})
				})
				for idx, cf := range conflicts[:min(4, len(conflicts))] {
					cf := cf
					cfLabel := cf.EventA.Title + " × " + cf.EventB.Title
					ui.Column().Key(fmt.Sprintf("cal-cf-row-%d", idx)).Style(
						style.Width(style.Fill), style.Padding(5, 7), style.Radius(8), style.Gap(2),
						style.Background(theme.Surface.Alpha(0.65)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(cfLabel).Children(func() {
						ui.Text(oneLine(cf.EventA.Title, 14)+" × "+oneLine(cf.EventB.Title, 14)).
							Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
						ui.Text(fmt.Sprintf(s.tr("%s · 重叠 %d 分钟", "%s · %dm overlap"), cf.EventB.StartAt.Format("01-02 15:04"), cf.OverlapMins)).
							Style(style.FontSize(10.5), style.TextColor(theme.ErrFg))
					}).OnClick(func() {
						dk := cf.EventA.StartAt.Format("2006-01-02")
						ve.calSelectedDay = dk
						ve.calMonth = time.Date(cf.EventA.StartAt.Year(), cf.EventA.StartAt.Month(), 1, 0, 0, 0, 0, now.Location())
						s.openViewCalendarEventInspector(cu, cf.EventA)
					})
				}
			})
		}

		// 3. Category Color Filters
		ui.Column().Key("cal-cat-filters").Style(
			style.Width(style.Fill), style.Padding(12), style.Radius(14), style.Gap(6),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Text(s.tr("分类筛选", "Categories")).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(theme.Ink3))
			for _, catID := range []string{"meeting", "deadline", "milestone", "focus", "personal", "todo"} {
				catID := catID
				lbl, pal := s.calendarCategoryMeta(catID)
				on := cu.catEnabled[catID] != false
				ui.Row().Key("cal-catf-"+catID).Style(
					style.Height(27), style.Padding(0, 6), style.Radius(7), style.Gap(8), style.Align(style.Center),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					boxBg := style.Transparent
					if on {
						boxBg = pal.Primary
					}
					ui.Box().Style(
						style.Width(14), style.Height(14), style.Radius(4),
						style.Background(boxBg), style.BorderWidth(1.5), style.BorderColor(pal.Primary),
						style.NoShrink(true),
					).Children(func() {
						if on {
							ui.Icon(lucide.Check()).Style(style.FontSize(10), style.TextColor(pal.OnPrimary), style.Margin(style.AutoMargin))
						}
					})
					txtCol := theme.Ink
					if !on {
						txtCol = theme.Ink3
					}
					ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(550), style.TextColor(txtCol), style.Grow(1))
					if cnt := catCounts[catID]; cnt > 0 {
						ui.Text(fmt.Sprint(cnt)).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					}
				}).OnClick(func() {
					cu.catEnabled[catID] = !on
					s.invalidate()
				})
			}
		})

		// 4. Quick Pending Tasks Strip
		ui.Column().Key("cal-side-todos").Style(
			style.Width(style.Fill), style.Padding(12), style.Radius(14), style.Gap(6),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				ui.Text(s.tr("待办事项", "Pending Tasks")).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(theme.Ink3), style.Grow(1))
				ui.Box().Key("cal-side-all-todos").Style(style.Cursor(style.CursorPointer)).
					Role(ui.RoleButton).Label(s.tr("全部待办", "All tasks")).Children(func() {
					ui.Text(s.tr("全部 →", "All →")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.Primary))
				}).OnClick(func() {
					cu.topTab = "tasks"
					s.invalidate()
				})
			})
			if len(openTodos) == 0 {
				ui.Text(s.tr("暂无待完成事项。", "No pending tasks.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			} else {
				for _, td := range openTodos[:min(4, len(openTodos))] {
					td := td
					overdue := td.Overdue(now)
					ui.Row().Key("cal-stodo-"+td.ID).Style(
						style.Padding(6, 8), style.Radius(8), style.Gap(7), style.Align(style.Center),
						style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Box().Key("cal-stodo-ck-"+td.ID).Style(
							style.Width(16), style.Height(16), style.Radius(8),
							style.BorderWidth(1.5), style.BorderColor(theme.Ink3),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("完成待办", "Complete")).OnClick(func() {
							if s.data != nil && s.data.Todos != nil {
								_, _, _ = s.data.Todos.SetDone([]string{td.ID}, true)
								s.invalidate()
							}
						})
						ui.Text(td.Title).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
						if td.Due != nil {
							dueCol := theme.Ink3
							if overdue {
								dueCol = theme.ErrFg
							}
							ui.Text(td.Due.Format("01/02")).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(dueCol), style.NoShrink(true))
						}
					})
				}
			}
		})
	})
}

// ==================== 24-HOUR WEEK & DAY TIME-GRID (LANOFFICE MORPHOLOGY) ====================

type timedGridBlock struct {
	ev    apps.CalendarEvent
	sm    int // start minute 0..1440
	em    int // end minute
	col   int
	ncols int
}

func layoutCalendarDayBlocks(evs []apps.CalendarEvent) []timedGridBlock {
	blocks := make([]timedGridBlock, 0, len(evs))
	for _, ev := range evs {
		sm := ev.StartAt.Hour()*60 + ev.StartAt.Minute()
		dur := int(ev.EndAt.Sub(ev.StartAt).Minutes() + 0.5)
		if dur < 25 {
			dur = 30
		}
		em := min(1440, sm+dur)
		blocks = append(blocks, timedGridBlock{ev: ev, sm: sm, em: em, ncols: 1})
	}
	sort.SliceStable(blocks, func(i, j int) bool {
		if blocks[i].sm != blocks[j].sm {
			return blocks[i].sm < blocks[j].sm
		}
		return blocks[i].em > blocks[j].em
	})

	var cluster []int
	clusterEnd := -1
	flush := func() {
		maxCol := 1
		for _, idx := range cluster {
			if blocks[idx].col+1 > maxCol {
				maxCol = blocks[idx].col + 1
			}
		}
		for _, idx := range cluster {
			blocks[idx].ncols = maxCol
		}
		cluster = nil
		clusterEnd = -1
	}

	for i := range blocks {
		if len(cluster) > 0 && blocks[i].sm >= clusterEnd {
			flush()
		}
		col := 0
		for {
			clash := false
			for _, idx := range cluster {
				if blocks[idx].col == col && blocks[i].sm < blocks[idx].em && blocks[i].em > blocks[idx].sm {
					clash = true
					break
				}
			}
			if !clash {
				break
			}
			col++
		}
		blocks[i].col = col
		cluster = append(cluster, i)
		if blocks[i].em > clusterEnd {
			clusterEnd = blocks[i].em
		}
	}
	if len(cluster) > 0 {
		flush()
	}
	return blocks
}

func (s *Shell) renderConsoleCalendarTimeGrid(
	ve *viewsExtState,
	cu *consoleCalUIState,
	events []apps.CalendarEvent,
	allTodos []apps.Todo,
	conflictIDs map[string]bool,
	days []time.Time,
	now time.Time,
) {
	accent := s.consoleAccent()
	const hourH = float32(46)
	const gutterW = float32(52)
	todayKey := now.Format("2006-01-02")
	nowMin := now.Hour()*60 + now.Minute()
	wds := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	if !s.isZH() {
		wds = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	}

	ui.Column().Key("cal-timegrid-card").Style(
		style.Width(style.Fill), style.Radius(14), style.Overflow(style.Clip),
		style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		// 1. Sticky Day Header Row
		ui.Row().Style(
			style.Width(style.Fill), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
			style.Background(theme.SurfaceLow),
		).Children(func() {
			ui.Box().Style(style.Width(gutterW), style.NoShrink(true))
			for _, d := range days {
				d := d
				dk := d.Format("2006-01-02")
				isT := dk == todayKey
				isSel := dk == ve.calSelectedDay
				ui.Row().Key("tg-hd-"+dk).Style(
					style.Grow(1), style.MinWidth(0), style.Padding(8, 4),
					style.Align(style.Center), style.Justify(style.Center), style.Gap(6),
					style.BorderWidth(0, 0, 0, 1), style.BorderColor(theme.Line),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(dk).Children(func() {
					dowCol := theme.Ink3
					if isT {
						dowCol = accent.Primary
					}
					ui.Text(wds[d.Weekday()]).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(dowCol))
					numBg := style.Transparent
					numFg := theme.Ink
					if isT {
						numBg = accent.Primary
						numFg = accent.OnPrimary
					} else if isSel {
						numBg = accent.Container
						numFg = accent.OnContainer
					}
					ui.Box().Style(
						style.Width(26), style.Height(26), style.Radius(13), style.Background(numBg),
					).Children(func() {
						ui.Text(fmt.Sprint(d.Day())).Style(style.FontSize(13), style.FontWeight(700), style.TextColor(numFg), style.Margin(style.AutoMargin))
					})
				}).OnClick(func() {
					ve.calSelectedDay = dk
					s.invalidate()
				})
			}
		})

		// 2. All-Day & Dated Todos Row
		ui.Row().Style(
			style.Width(style.Fill), style.MinHeight(28),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
			style.Background(theme.SurfaceLowest),
		).Children(func() {
			ui.Box().Style(style.Width(gutterW), style.Padding(4, 6), style.NoShrink(true)).Children(func() {
				ui.Text(s.tr("全天", "All-day")).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
			})
			for _, d := range days {
				d := d
				dk := d.Format("2006-01-02")
				ui.Column().Key("tg-ad-"+dk).Style(
					style.Grow(1), style.MinWidth(0), style.Padding(3, 4), style.Gap(2),
					style.BorderWidth(0, 0, 0, 1), style.BorderColor(theme.Line),
					style.Cursor(style.CursorPointer),
				).Children(func() {
					for _, ev := range events {
						ev := ev
						if ev.AllDay && ev.StartAt.Format("2006-01-02") == dk {
							_, pal := s.calendarCategoryMeta(ev.Category)
							ui.Box().Key("tg-adev-"+ev.ID).Style(
								style.Width(style.Fill), style.Padding(2, 6), style.Radius(5),
								style.Background(pal.Container), style.BorderWidth(0, 0, 0, 3), style.BorderColor(pal.Primary),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(ev.Title).Children(func() {
								ui.Text(ev.Title).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(pal.OnContainer), style.SingleLine(true))
							}).OnClick(func() {
								s.openViewCalendarEventInspector(cu, ev)
							})
						}
					}
					if cu.catEnabled["todo"] != false {
						_, tdPal := s.calendarCategoryMeta("todo")
						for _, td := range allTodos {
							td := td
							if td.Due != nil && td.Due.In(now.Location()).Format("2006-01-02") == dk {
								mark := "☐ "
								if td.Done {
									mark = "☑ "
								}
								ui.Box().Key("tg-adtd-"+td.ID).Style(
									style.Width(style.Fill), style.Padding(2, 6), style.Radius(5),
									style.Background(tdPal.Container.Alpha(0.75)),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(td.Title).Children(func() {
									ui.Text(mark+td.Title).Style(style.FontSize(10.5), style.FontWeight(550), style.TextColor(tdPal.OnContainer), style.SingleLine(true))
								}).OnClick(func() {
									if s.data != nil && s.data.Todos != nil {
										_, _, _ = s.data.Todos.SetDone([]string{td.ID}, !td.Done)
										s.invalidate()
									}
								})
							}
						}
					}
				}).OnClick(func() {
					s.openNewCalendarEventInspector(ve, cu, d, 9, true)
				})
			}
		})

		// 3. Scrollable 24-Hour Grid Canvas (00:00..23:00 with multi-column overlap blocks & live Red Now Line)
		if cu.tgScroll == nil {
			cu.tgScroll = ui.NewScrollState()
		}
		if !cu.tgScrolledInit {
			cu.tgScrolledInit = true
			cu.tgScroll.ScrollTo(0, 7.5*hourH)
		}
		ui.ScrollView().Key("cal-tg-scroll").TrackScroll(cu.tgScroll).Style(
			style.Width(style.Fill), style.Height(520),
		).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(24*hourH)).Children(func() {
				// Hour Gutter
				ui.Box().Style(style.Width(gutterW), style.Height(24*hourH), style.NoShrink(true)).Children(func() {
					for h := 0; h < 24; h++ {
						if h > 0 {
							ui.Text(fmt.Sprintf("%02d:00", h)).Style(
								style.Position(style.Absolute), style.Top(float32(h)*hourH-7), style.Right(6),
								style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3),
							)
						}
					}
					for _, d := range days {
						if d.Format("2006-01-02") == todayKey {
							nowY := float32(nowMin) / 60.0 * hourH
							ui.Box().Style(
								style.Position(style.Absolute), style.Top(max(0, nowY-8)), style.Right(4),
								style.Padding(1, 4), style.Radius(4), style.Background(theme.ErrFg),
							).Children(func() {
								ui.Text(now.Format("15:04")).Style(style.Font(mono), style.FontSize(9.5), style.FontWeight(700), style.TextColor(theme.SurfaceLowest))
							})
							break
						}
					}
				})

				// Day Columns
				for _, d := range days {
					d := d
					dk := d.Format("2006-01-02")
					isT := dk == todayKey
					colBg := style.Transparent
					if isT {
						colBg = accent.Container.Alpha(0.16)
					} else if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
						colBg = theme.SurfaceLow.Alpha(0.45)
					}

					var dayTimed []apps.CalendarEvent
					for _, ev := range events {
						if !ev.AllDay && ev.StartAt.Format("2006-01-02") == dk {
							dayTimed = append(dayTimed, ev)
						}
					}
					laidOut := layoutCalendarDayBlocks(dayTimed)

					ui.Box().Key("tg-col-"+dk).Style(
						style.Grow(1), style.MinWidth(0), style.Height(24*hourH),
						style.Background(colBg),
						style.BorderWidth(0, 0, 0, 1), style.BorderColor(theme.Line),
					).Children(func() {
						// Clickable hour slots
						for h := 0; h < 24; h++ {
							h := h
							ui.Box().Key(fmt.Sprintf("tg-slot-%s-%d", dk, h)).Style(
								style.Position(style.Absolute), style.Left(0), style.Right(0),
								style.Top(float32(h)*hourH), style.Height(hourH),
								style.BorderWidth(1, 0, 0, 0), style.BorderColor(theme.Line.Alpha(0.65)),
								style.Hover(style.Background(theme.SurfaceHigh.Alpha(0.4))),
								style.Cursor(style.CursorPointer),
							).OnClick(func() {
								ve.calSelectedDay = dk
								s.openNewCalendarEventInspector(ve, cu, d, h, false)
							})
						}

						// Positioned Event Blocks (proportional flex columns for overlapping events at any window width)
						for _, blk := range laidOut {
							blk := blk
							ev := blk.ev
							_, pal := s.calendarCategoryMeta(ev.Category)
							topPx := float32(blk.sm)/60.0*hourH + 1
							hPx := max(22, float32(blk.em-blk.sm)/60.0*hourH-2)
							isConflict := conflictIDs[ev.ID]
							isSel := cu.selectedEventID == ev.ID

							borderC := pal.Primary
							if isConflict {
								borderC = theme.ErrFg
							}
							cardSt := style.Of(
								style.Grow(1), style.MinWidth(0), style.Height(hPx),
								style.Padding(3, 6), style.Radius(6),
								style.Background(pal.Container),
								style.BorderWidth(0, 0, 0, 3), style.BorderColor(borderC),
								style.Overflow(style.Clip), style.Cursor(style.CursorPointer),
							)
							if isSel {
								cardSt = style.Of(cardSt, style.Shadow(theme.PopShadow))
							}

							ui.Row().Key("tg-ev-row-"+ev.ID).Style(
								style.Position(style.Absolute),
								style.Top(topPx), style.Height(hPx),
								style.Left(2), style.Right(2), style.Gap(2),
							).PassThrough(true).Children(func() {
								if blk.col > 0 {
									ui.Box().Style(style.Grow(float32(blk.col)), style.MinWidth(0)).PassThrough(true)
								}
								ui.Column().Key("tg-ev-" + ev.ID).Style(cardSt).Role(ui.RoleButton).Label(ev.Title).Children(func() {
									ui.Row().Style(style.Align(style.Center), style.Gap(3)).Children(func() {
										tSt := style.Of(style.FontSize(11), style.FontWeight(650), style.TextColor(pal.OnContainer), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
										if ev.Completed {
											tSt = style.Of(tSt, style.Strikethrough(true))
										}
										ui.Text(ev.Title).Style(tSt)
										if isConflict {
											ui.Text("!").Style(style.FontSize(10.5), style.FontWeight(800), style.TextColor(theme.ErrFg), style.NoShrink(true))
										}
									})
									if hPx >= 36 {
										meta := ev.StartAt.Format("15:04") + "–" + ev.EndAt.Format("15:04")
										if ev.Location != "" {
											meta += " · " + ev.Location
										}
										ui.Text(meta).Style(style.FontSize(9.5), style.TextColor(pal.OnContainer.Alpha(0.82)), style.SingleLine(true))
									}
								}).OnClick(func() {
									s.openViewCalendarEventInspector(cu, ev)
								})
								if rem := blk.ncols - 1 - blk.col; rem > 0 {
									ui.Box().Style(style.Grow(float32(rem)), style.MinWidth(0)).PassThrough(true)
								}
							})
						}

						// Live Red "Now" Line
						if isT {
							nowY := float32(nowMin) / 60.0 * hourH
							ui.Box().Style(
								style.Position(style.Absolute), style.Left(0), style.Right(0),
								style.Top(nowY), style.Height(1.5), style.Background(theme.ErrFg),
							).PassThrough(true)
							ui.Box().Style(
								style.Position(style.Absolute), style.Left(-3), style.Top(nowY-3.5),
								style.Width(8), style.Height(8), style.Radius(4), style.Background(theme.ErrFg),
							).PassThrough(true)
						}
					})
				}
			})
		})
	})
}

// ==================== POLISHED MONTHLY GRID & SELECTED-DAY AGENDA ====================

func (s *Shell) renderConsoleCalendarMonthStage(
	ve *viewsExtState,
	cu *consoleCalUIState,
	events []apps.CalendarEvent,
	allTodos []apps.Todo,
	conflictIDs map[string]bool,
	conflictDays map[string]bool,
	selDate, now time.Time,
) {
	accent := s.consoleAccent()
	byDay := map[string][]apps.CalendarEvent{}
	for _, ev := range events {
		dk := ev.StartAt.Format("2006-01-02")
		byDay[dk] = append(byDay[dk], ev)
	}
	todosByDay := map[string][]apps.Todo{}
	if cu.catEnabled["todo"] != false {
		for _, td := range allTodos {
			if td.Due != nil {
				dk := td.Due.In(now.Location()).Format("2006-01-02")
				todosByDay[dk] = append(todosByDay[dk], td)
			}
		}
	}

	firstDay := time.Date(ve.calMonth.Year(), ve.calMonth.Month(), 1, 0, 0, 0, 0, now.Location())
	offset := (int(firstDay.Weekday()) + 6) % 7
	gridStart := firstDay.AddDate(0, 0, -offset)
	todayKey := now.Format("2006-01-02")

	s.consoleCard("c-cal-grid", func() {
		wds := []string{
			s.tr("周一", "Mon"), s.tr("周二", "Tue"), s.tr("周三", "Wed"),
			s.tr("周四", "Thu"), s.tr("周五", "Fri"), s.tr("周六", "Sat"), s.tr("周日", "Sun"),
		}
		ui.Row().Style(style.Gap(6), style.Width(style.Fill)).Children(func() {
			for _, wd := range wds {
				ui.Box().Style(style.Grow(1), style.MinWidth(0), style.Padding(3, 4)).Children(func() {
					ui.Text(wd).Style(style.FontSize(11), style.FontWeight(650), style.TextColor(theme.Ink3))
				})
			}
		})

		for w := 0; w < 6; w++ {
			weekStart := gridStart.AddDate(0, 0, w*7)
			if w == 5 && weekStart.Month() != firstDay.Month() {
				break
			}
			ui.Row().Key(fmt.Sprintf("cal-wk-%d", w)).Style(style.Gap(6), style.Width(style.Fill)).Children(func() {
				for d := 0; d < 7; d++ {
					day := weekStart.AddDate(0, 0, d)
					dk := day.Format("2006-01-02")
					inMonth := day.Month() == firstDay.Month()
					isToday := dk == todayKey
					isSel := dk == ve.calSelectedDay
					dayEvs := byDay[dk]
					dayTds := todosByDay[dk]

					cellBg := theme.SurfaceLow
					cellBorder := theme.Line
					if !inMonth {
						cellBg = theme.Surface.Alpha(0.55)
					}
					if isSel {
						cellBg = theme.SurfaceLowest
						cellBorder = accent.Primary
					}
					numFg := theme.Ink
					if !inMonth {
						numFg = theme.Ink3.Alpha(0.55)
					}

					ui.Column().Key("cal-cell-"+dk).Style(
						style.Grow(1), style.MinWidth(0), style.Height(94),
						style.Padding(6, 7), style.Radius(11), style.Gap(3),
						style.Background(cellBg), style.BorderWidth(1), style.BorderColor(cellBorder),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						style.Overflow(style.Clip),
					).Role(ui.RoleButton).Label(dk).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
							if isToday {
								ui.Box().Style(
									style.Width(21), style.Height(21), style.Radius(11),
									style.Background(accent.Primary),
								).Children(func() {
									ui.Text(fmt.Sprint(day.Day())).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
								})
							} else {
								ui.Text(fmt.Sprint(day.Day())).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(numFg))
							}
							ui.Spacer()
							if conflictDays[dk] {
								ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(theme.ErrFg))
							}
						})

						shown := 0
						for _, ev := range dayEvs {
							if shown >= 2 {
								break
							}
							ev := ev
							_, pal := s.calendarCategoryMeta(ev.Category)
							chipTxt := ev.Title
							if !ev.AllDay {
								chipTxt = ev.StartAt.Format("15:04") + " " + ev.Title
							}
							ui.Box().Key("mchip-"+ev.ID).Style(
								style.Width(style.Fill), style.Padding(2, 5), style.Radius(5),
								style.Background(pal.Container), style.BorderWidth(0, 0, 0, 2.5), style.BorderColor(pal.Primary),
							).Children(func() {
								tSt := style.Of(style.FontSize(10), style.FontWeight(600), style.TextColor(pal.OnContainer), style.SingleLine(true))
								if ev.Completed {
									tSt = style.Of(tSt, style.Strikethrough(true))
								}
								ui.Text(oneLine(chipTxt, 14)).Style(tSt)
							})
							shown++
						}
						for _, td := range dayTds {
							if shown >= 2 {
								break
							}
							_, tdPal := s.calendarCategoryMeta("todo")
							mark := "☐ "
							if td.Done {
								mark = "☑ "
							}
							ui.Box().Style(
								style.Width(style.Fill), style.Padding(2, 5), style.Radius(5),
								style.Background(tdPal.Container.Alpha(0.75)),
							).Children(func() {
								ui.Text(oneLine(mark+td.Title, 14)).Style(style.FontSize(10), style.FontWeight(550), style.TextColor(tdPal.OnContainer), style.SingleLine(true))
							})
							shown++
						}
						total := len(dayEvs) + len(dayTds)
						if total > shown {
							ui.Text(fmt.Sprintf(s.tr("+%d 项", "+%d more"), total-shown)).
								Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.Ink3))
						}
					}).OnClick(func() {
						ve.calSelectedDay = dk
						ve.calDate = dk
						s.setStr("console:cal:date", &ve.calDate, dk)
						s.invalidate()
					})
				}
			})
		}
	})

	// Selected-Day Agenda Strip below Month Grid
	selEvs := byDay[ve.calSelectedDay]
	selTds := todosByDay[ve.calSelectedDay]
	s.consoleCard("c-cal-day-agenda", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("%s 日程与待办（%d）", "%s Agenda (%d)"), ve.calSelectedDay, len(selEvs)+len(selTds))).
				Style(style.FontSize(14), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1))
			s.consoleQuietBtn("cal-open-daygrid", s.tr("查看当日 24h 时间轴", "24h Timeline"), func() {
				ve.calViewMode = "day_grid"
				s.invalidate()
			})
			s.consoleTintedBtn("cal-add-sel", s.tr("+ 在当日新建", "+ Add on day"), func() {
				s.openNewCalendarEventInspector(ve, cu, selDate, 10, false)
			})
		})
		if len(selEvs) == 0 && len(selTds) == 0 {
			ui.Text(s.tr("当天暂无日程安排。", "No events scheduled on this day.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			return
		}
		for _, ev := range selEvs {
			s.renderLanOfficeAgendaEventRow(ve, cu, ev, conflictIDs[ev.ID])
		}
		for _, td := range selTds {
			s.renderLanOfficeAgendaTodoRow(td, now)
		}
	})
}

// ==================== LANOFFICE GROUPED AGENDA & FLAT LIST ====================

func (s *Shell) renderLanOfficeAgendaEventRow(ve *viewsExtState, cu *consoleCalUIState, ev apps.CalendarEvent, hasConflict bool) {
	catLbl, pal := s.calendarCategoryMeta(ev.Category)
	isSel := cu.selectedEventID == ev.ID
	borderC := theme.Line
	if isSel {
		borderC = pal.Primary
	}

	ui.Row().Key("cev-"+ev.ID).Style(
		style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(borderC),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(ev.Title).Children(func() {
		// Completion circle button
		ckBg := style.Transparent
		ckBorder := theme.Ink3
		if ev.Completed {
			ckBg = theme.OkFg
			ckBorder = theme.OkFg
		}
		ui.Box().Key("cev-ck-"+ev.ID).Style(
			style.Width(18), style.Height(18), style.Radius(9),
			style.Background(ckBg), style.BorderWidth(1.5), style.BorderColor(ckBorder),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("切换完成状态", "Toggle completed")).Children(func() {
			if ev.Completed {
				ui.Icon(lucide.Check()).Style(style.FontSize(11), style.TextColor(theme.SurfaceLowest), style.Margin(style.AutoMargin))
			}
		}).OnClick(func() {
			if s.data != nil && s.data.Calendar != nil {
				_, _ = s.data.Calendar.SetCompleted(ev.ID, !ev.Completed)
				s.invalidate()
			}
		})

		// 3px Category Color Bar
		ui.Box().Style(style.Width(3.5), style.Height(30), style.Radius(2), style.Background(pal.Primary), style.NoShrink(true))

		// Main Title & Metadata
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(7), style.Wrap(true)).Children(func() {
				tSt := style.Of(style.FontSize(13.5), style.FontWeight(650), style.TextColor(theme.Ink), style.SingleLine(true))
				if ev.Completed {
					tSt = style.Of(tSt, style.TextColor(theme.Ink3), style.Strikethrough(true))
				}
				ui.Text(ev.Title).Style(tSt)
				s.consolePill(catLbl, pal.Container, pal.OnContainer)
				if hasConflict {
					s.consolePill(s.tr("时间冲突", "Overlap"), theme.ErrBg, theme.ErrFg)
				}
			})

			var metaParts []string
			if !ev.AllDay {
				if dur := formatEventDurationText(s, ev.StartAt, ev.EndAt); dur != "" {
					metaParts = append(metaParts, dur)
				}
			}
			if len(ev.RemindBeforeMins) > 0 {
				metaParts = append(metaParts, apps.FormatRemindOffsets(ev.RemindBeforeMins, s.isZH()))
			}
			if ev.Location != "" {
				metaParts = append(metaParts, "📍 "+ev.Location)
			}
			if len(metaParts) > 0 {
				ui.Text(strings.Join(metaParts, " · ")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
			}
		})

		// Right Time Column + Quick Edit & Delete
		if ev.AllDay {
			ui.Text(s.tr("全天", "All-day")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2), style.NoShrink(true))
		} else {
			ui.Column().Style(style.Align(style.End), style.NoShrink(true)).Children(func() {
				ui.Text(ev.StartAt.Format("01-02 15:04")).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(ev.EndAt.Format("15:04")).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
			})
		}

		s.consoleGhostBtn("cev-edit-"+ev.ID, s.tr("编辑", "Edit"), func() {
			s.openEditCalendarEventInspector(ve, cu, ev)
		})
		cevConfirmKey := "cev:" + ev.ID
		if s.isDeleteConfirmArmed(cevConfirmKey) {
			s.renderInlineDeleteConfirmPills("cev-del-"+ev.ID, s.tr("确认删除", "Delete"), true, func() {
				s.console.deleteConfirmKey = ""
				if s.data == nil || s.data.Calendar == nil {
					s.viewsSetNotice(s.tr("删除日程失败：存储不可用", "Failed to delete event: store unavailable"))
					return
				}
				if _, err := s.data.Calendar.Delete([]string{ev.ID}); err != nil {
					s.viewsSetNotice(s.tr("删除日程失败：", "Failed to delete event: ") + err.Error())
					return
				}
				if cu.selectedEventID == ev.ID {
					cu.selectedEventID = ""
					cu.inspectorMode = ""
				}
				s.viewsSetNotice(s.tr("已删除日程：", "Deleted event: ") + ev.Title)
			})
		} else {
			s.consoleGhostBtn("cev-del-"+ev.ID, s.tr("删除", "Delete"), func() {
				s.armDeleteConfirm(cevConfirmKey)
			})
		}
	}).OnClick(func() {
		s.openViewCalendarEventInspector(cu, ev)
	})
}

func (s *Shell) renderLanOfficeAgendaTodoRow(td apps.Todo, now time.Time) {
	_, pal := s.calendarCategoryMeta("todo")
	ui.Row().Key("ctd-"+td.ID).Style(
		style.Width(style.Fill), style.Padding(9, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ckBg := style.Transparent
		if td.Done {
			ckBg = theme.OkFg
		}
		ui.Box().Key("ctd-ck-"+td.ID).Style(
			style.Width(18), style.Height(18), style.Radius(9),
			style.Background(ckBg), style.BorderWidth(1.5), style.BorderColor(pal.Primary),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(td.Title).Children(func() {
			if td.Done {
				ui.Icon(lucide.Check()).Style(style.FontSize(11), style.TextColor(theme.SurfaceLowest), style.Margin(style.AutoMargin))
			}
		}).OnClick(func() {
			if s.data != nil && s.data.Todos != nil {
				_, _, _ = s.data.Todos.SetDone([]string{td.ID}, !td.Done)
				s.invalidate()
			}
		})
		ui.Box().Style(style.Width(3.5), style.Height(26), style.Radius(2), style.Background(pal.Primary), style.NoShrink(true))
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			tSt := style.Of(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
			if td.Done {
				tSt = style.Of(tSt, style.TextColor(theme.Ink3), style.Strikethrough(true))
			}
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(td.Title).Style(tSt)
				s.consolePill(s.tr("待办", "Todo"), pal.Container, pal.OnContainer)
				if td.Priority == "high" {
					s.consolePill(s.tr("高优", "High"), theme.ErrBg, theme.ErrFg)
				}
			})
		})
		if td.Due != nil {
			dueCol := theme.Ink2
			if td.Overdue(now) {
				dueCol = theme.ErrFg
			}
			ui.Text(td.Due.Format("01-02 15:04")).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(600), style.TextColor(dueCol), style.NoShrink(true))
		}
	})
}

func (s *Shell) renderConsoleCalendarGroupedAgenda(
	ve *viewsExtState,
	cu *consoleCalUIState,
	events []apps.CalendarEvent,
	allTodos []apps.Todo,
	conflictIDs map[string]bool,
	now time.Time,
) {
	accent := s.consoleAccent()
	today := startOfLocalDay(now)
	tomorrow := today.AddDate(0, 0, 1)

	type dayGroup struct {
		day    time.Time
		events []apps.CalendarEvent
		todos  []apps.Todo
	}
	groupMap := map[string]*dayGroup{}
	var keys []string
	ensureDay := func(d time.Time) *dayGroup {
		sd := startOfLocalDay(d)
		k := sd.Format("2006-01-02")
		g, ok := groupMap[k]
		if !ok {
			g = &dayGroup{day: sd}
			groupMap[k] = g
			keys = append(keys, k)
		}
		return g
	}
	for _, ev := range events {
		ensureDay(ev.StartAt).events = append(ensureDay(ev.StartAt).events, ev)
	}
	if cu.catEnabled["todo"] != false {
		for _, td := range allTodos {
			if td.Due != nil {
				ensureDay(td.Due.In(now.Location())).todos = append(ensureDay(td.Due.In(now.Location())).todos, td)
			}
		}
	}
	sort.Strings(keys)

	s.consoleCard("c-cal-agenda-grouped", func() {
		if len(keys) == 0 {
			ui.Text(s.tr("近期暂无日程安排，点击右上角「+ 新建日程」或在聊天中直接告诉我会议与截止时间。", "No upcoming schedule items yet.")).
				Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		wds := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
		for idx, k := range keys {
			g := groupMap[k]
			isT := g.day.Equal(today)
			relLbl := wds[g.day.Weekday()]
			if !s.isZH() {
				relLbl = g.day.Format("Mon")
			}
			if isT {
				relLbl = s.tr("今天", "Today")
			} else if g.day.Equal(tomorrow) {
				relLbl = s.tr("明天", "Tomorrow")
			}

			if idx > 0 {
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
			}
			ui.Row().Key("cal-ag-grp-"+k).Style(
				style.Width(style.Fill), style.Padding(8, 0), style.Gap(14), style.Align(style.Start),
			).Children(func() {
				numCol := theme.Ink
				subCol := theme.Ink3
				if isT {
					numCol = accent.Primary
					subCol = accent.Primary
				}
				ui.Column().Style(style.Width(84), style.NoShrink(true), style.Gap(2), style.Padding(4, 0, 0, 0)).Children(func() {
					ui.Row().Style(style.Align(style.Baseline), style.Gap(6)).Children(func() {
						ui.Text(fmt.Sprint(g.day.Day())).Style(style.Font(theme.Display), style.FontSize(22), style.FontWeight(700), style.TextColor(numCol))
						ui.Text(relLbl).Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(subCol))
					})
					ui.Text(g.day.Format("2006-01")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(6)).Children(func() {
					for _, ev := range g.events {
						s.renderLanOfficeAgendaEventRow(ve, cu, ev, conflictIDs[ev.ID])
					}
					for _, td := range g.todos {
						s.renderLanOfficeAgendaTodoRow(td, now)
					}
				})
			})
		}
	})
}

func (s *Shell) renderConsoleCalendarFlatList(
	ve *viewsExtState,
	cu *consoleCalUIState,
	events []apps.CalendarEvent,
	conflictIDs map[string]bool,
	now time.Time,
) {
	_ = now
	s.consoleCard("c-cal-list", func() {
		if len(events) == 0 {
			ui.Text(s.tr("近期暂无日程安排，点击右上角「+ 新建日程」或在主聊天中直接说「帮我约明天下午 3 点产品评审」。", "No upcoming calendar events yet.")).
				Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		for _, ev := range events {
			s.renderLanOfficeAgendaEventRow(ve, cu, ev, conflictIDs[ev.ID])
		}
	})
}

// ==================== RIGHT EVENT INSPECTOR & RICH CREATE/EDIT FORM ====================

func (s *Shell) renderConsoleCalendarEventFormCard(ve *viewsExtState, cu *consoleCalUIState, now time.Time, inSideInspector bool) {
	accent := s.consoleAccent()
	isEdit := cu.inspectorMode == "edit" && cu.selectedEventID != ""

	saveEvent := func() {
		title := strings.TrimSpace(s.strSig("console:cal:title", &ve.calTitle).Peek())
		dStr := strings.TrimSpace(s.strSig("console:cal:date", &ve.calDate).Peek())
		tStr := strings.TrimSpace(s.strSig("console:cal:time", &ve.calTime).Peek())
		edStr := strings.TrimSpace(s.strSig("console:cal:enddate", &cu.formEndDate).Peek())
		etStr := strings.TrimSpace(s.strSig("console:cal:endtime", &cu.formEndTime).Peek())
		loc := strings.TrimSpace(s.strSig("console:cal:loc", &cu.formLocation).Peek())
		notes := strings.TrimSpace(s.strSig("console:cal:notes", &cu.formNotes).Peek())

		if title == "" || s.data == nil || s.data.Calendar == nil {
			return
		}
		var startAt, endAt time.Time
		var err error
		if cu.formAllDay {
			startAt, err = time.ParseInLocation("2006-01-02", dStr, now.Location())
			if err != nil {
				startAt = startOfLocalDay(now)
			}
			endAt = startAt.Add(24 * time.Hour)
		} else {
			startAt, err = time.ParseInLocation("2006-01-02 15:04", dStr+" "+tStr, now.Location())
			if err != nil {
				startAt = now.Add(time.Hour).Truncate(time.Minute)
			}
			if edStr == "" {
				edStr = startAt.Format("2006-01-02")
			}
			endAt, err = time.ParseInLocation("2006-01-02 15:04", edStr+" "+etStr, now.Location())
			if err != nil || !endAt.After(startAt) {
				endAt = startAt.Add(time.Hour)
			}
		}

		cat := ve.calCat
		if cat == "" {
			cat = "meeting"
		}
		offsets := apps.NormalizeRemindOffsets(cu.formReminders)

		if isEdit {
			updated, uErr := s.data.Calendar.Update(cu.selectedEventID, func(ev *apps.CalendarEvent) {
				ev.Title = title
				ev.StartAt = startAt
				ev.EndAt = endAt
				ev.AllDay = cu.formAllDay
				ev.Completed = cu.formCompleted
				ev.Category = cat
				ev.Location = loc
				ev.Notes = notes
				ev.RemindBeforeMins = offsets
			})
			if uErr != nil {
				s.viewsSetNotice(uErr.Error())
				return
			}
			cu.inspectorMode = "view"
			cu.selectedEventID = updated.ID
			s.viewsSetNotice(s.tr("已更新日程：", "Updated event: ") + updated.Title)
			s.invalidate()
			return
		}

		created, aErr := s.data.Calendar.Add(apps.NewCalendarEvent{
			Title:            title,
			StartAt:          startAt,
			EndAt:            endAt,
			AllDay:           cu.formAllDay,
			Completed:        cu.formCompleted,
			Category:         cat,
			Location:         loc,
			Notes:            notes,
			RemindBeforeMins: offsets,
		})
		if aErr != nil {
			s.viewsSetNotice(aErr.Error())
			return
		}
		s.setStr("console:cal:title", &ve.calTitle, "")
		s.setStr("console:cal:loc", &cu.formLocation, "")
		s.setStr("console:cal:notes", &cu.formNotes, "")
		ve.calAddOpen = false
		cu.inspectorMode = ""
		ve.calSelectedDay = created.StartAt.Format("2006-01-02")
		ve.calMonth = time.Date(created.StartAt.Year(), created.StartAt.Month(), 1, 0, 0, 0, 0, now.Location())
		s.viewsSetNotice(s.tr("已添加日程：", "Added event: ") + created.Title)
		s.invalidate()
	}

	bodyFn := func() {
		hdr := s.tr("新建日程安排", "Create Schedule Event")
		if isEdit {
			hdr = s.tr("编辑日程安排", "Edit Schedule Event")
		}
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(hdr).Style(style.FontSize(14.5), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1))
			s.consoleToggleSwitch("cal-form-allday", s.tr("全天", "All-day"), cu.formAllDay, func() {
				cu.formAllDay = !cu.formAllDay
				s.invalidate()
			})
			ui.Text(s.tr("全天", "All-day")).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Padding(0, 0, 0, 4))
		})

		s.bindInput("console:cal:title", &ve.calTitle, nil).
			Placeholder(s.tr("日程名称（如：产品评审会 / 提交答辩状）", "Event title")).
			OnSubmit(saveEvent).Key("cal-in-t").Style(style.Width(style.Fill), s.consoleInputStyle())

		// Start / End timing row
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("开始", "Start")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink3))
			s.bindInput("console:cal:date", &ve.calDate, nil).
				Placeholder("YYYY-MM-DD").Key("cal-in-d").Style(style.Width(116), s.consoleInputStyle())
			if !cu.formAllDay {
				s.bindInput("console:cal:time", &ve.calTime, nil).
					Placeholder("15:00").Key("cal-in-tm").Style(style.Width(76), s.consoleInputStyle())
				ui.Text("→").Style(style.FontSize(12), style.TextColor(theme.Ink3))
				s.bindInput("console:cal:enddate", &cu.formEndDate, nil).
					Placeholder("YYYY-MM-DD").Key("cal-in-ed").Style(style.Width(116), s.consoleInputStyle())
				s.bindInput("console:cal:endtime", &cu.formEndTime, nil).
					Placeholder("16:00").Key("cal-in-etm").Style(style.Width(76), s.consoleInputStyle())
			}
		})

		// Category Color Pills
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("分类：", "Category:")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink3))
			for _, catID := range []string{"meeting", "milestone", "focus", "deadline", "personal"} {
				catID := catID
				lbl, pal := s.calendarCategoryMeta(catID)
				act := ve.calCat == catID
				bg, fg, borderC := theme.SurfaceLow, theme.Ink2, theme.Line
				if act {
					bg, fg, borderC = pal.Container, pal.OnContainer, pal.Primary
				}
				ui.Row().Key("cal-cat-"+catID).Style(
					style.Height(26), style.Padding(0, 10), style.Radius(mgBtnRadius), style.Gap(5), style.Align(style.Center),
					style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(pal.Primary))
					ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg))
				}).OnClick(func() {
					ve.calCat = catID
					s.invalidate()
				})
			}
		})

		// Multi-offset Advance Reminders (auto-synced 1:1 with Data.Reminders)
		ui.Column().Style(style.Gap(5)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(5)).Children(func() {
				ui.Icon(lucide.Bell()).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				ui.Text(s.tr("定时与提前提醒（改期或完成后自动同步）", "Advance Reminders (auto-synced)")).
					Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink3))
			})
			ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
				for _, mins := range calendarRemindPresets {
					mins := mins
					on := slices.Contains(cu.formReminders, mins)
					bg, fg, borderC := theme.SurfaceLow, theme.Ink2, theme.Line
					if on {
						bg, fg, borderC = accent.Container, accent.OnContainer, accent.Primary
					}
					lbl := s.calendarRemindChipLabel(mins)
					ui.Row().Key(fmt.Sprintf("cal-rem-%d", mins)).Style(
						style.Height(26), style.Padding(0, 10), style.Radius(mgBtnRadius), style.Align(style.Center),
						style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(fg))
					}).OnClick(func() {
						if on {
							var kept []int
							for _, x := range cu.formReminders {
								if x != mins {
									kept = append(kept, x)
								}
							}
							cu.formReminders = kept
						} else {
							cu.formReminders = apps.NormalizeRemindOffsets(append(cu.formReminders, mins))
						}
						s.invalidate()
					})
				}
			})
		})

		// Location & Notes
		ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
			s.bindInput("console:cal:loc", &cu.formLocation, nil).
				Placeholder(s.tr("地点 / 会议室 / 线上链接（可选）", "Location or link (optional)")).
				Key("cal-in-loc").Style(style.Grow(1), style.MinWidth(160), s.consoleInputStyle())
			s.bindInput("console:cal:notes", &cu.formNotes, nil).
				Placeholder(s.tr("备注说明 / 议程要点（可选）", "Notes or agenda (optional)")).
				Key("cal-in-notes").Style(style.Grow(1), style.MinWidth(180), s.consoleInputStyle())
		})

		ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
			s.consoleQuietBtn("cal-cancel", s.tr("取消", "Cancel"), func() {
				ve.calAddOpen = false
				if isEdit {
					cu.inspectorMode = "view"
				} else {
					cu.inspectorMode = ""
				}
				s.invalidate()
			})
			s.consolePrimaryBtn("cal-save-btn", s.tr("保存日程", "Save"), saveEvent)
		})
	}

	if inSideInspector {
		ui.Column().Key("cal-side-edit-body").Style(style.Width(style.Fill), style.Gap(10)).Children(bodyFn)
		return
	}
	s.consoleCard("c-cal-form", bodyFn)
}

// renderConsoleCalendarNewInspector is the "+ 新建日程" form: the right-hand
// inspector column in the Console, a dialog over a floating card (which has
// no room for a column).
func (s *Shell) renderConsoleCalendarNewInspector(ve *viewsExtState, cu *consoleCalUIState, now time.Time) {
	closeNew := func() {
		ve.calAddOpen = false
		cu.inspectorMode = ""
		s.invalidate()
	}
	if s.currentSurfaceHost() == HostFloatingCard {
		s.consoleModalDialog("cal-new-dialog", s.tr("新日程", "New Event"), "", 460, closeNew, func() {
			s.renderConsoleCalendarEventFormCard(ve, cu, now, true)
		})
		return
	}
	ui.Column().Key("cal-right-inspector").Style(
		style.Width(316), style.NoShrink(true), style.Padding(14, 16), style.Radius(14), style.Gap(12),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Box().Style(style.Width(9), style.Height(9), style.Radius(3), style.Background(s.consoleAccent().Primary))
			ui.Text(s.tr("新日程", "New Event")).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink2), style.Grow(1))
			s.consoleGhostBtn("cal-new-close", "×", closeNew).Label(s.tr("关闭新建日程", "Close new event"))
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
		s.renderConsoleCalendarEventFormCard(ve, cu, now, true)
	})
}

func (s *Shell) renderConsoleCalendarInspector(
	ve *viewsExtState,
	cu *consoleCalUIState,
	ev apps.CalendarEvent,
	allConflicts []apps.CalendarConflict,
	now time.Time,
	inDialog bool, // the dialog brings the frame and the close button
) {
	catLbl, pal := s.calendarCategoryMeta(ev.Category)
	armed := cu.armedEventDelID == ev.ID

	var myConflicts []apps.CalendarConflict
	for _, cf := range allConflicts {
		if cf.EventA.ID == ev.ID || cf.EventB.ID == ev.ID {
			myConflicts = append(myConflicts, cf)
		}
	}

	frame := style.Of(
		style.Width(316), style.NoShrink(true), style.Padding(14, 16), style.Radius(14), style.Gap(12),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
	)
	if inDialog {
		frame = style.Of(style.Width(style.Fill), style.Gap(12))
	}
	ui.Column().Key("cal-right-inspector").Style(frame).Children(func() {
		// Inspector Top Header
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Box().Style(style.Width(9), style.Height(9), style.Radius(3), style.Background(pal.Primary))
			kicker := s.tr("日程详情", "Event Details")
			if cu.inspectorMode == "edit" {
				kicker = s.tr("编辑日程", "Edit Event")
			}
			ui.Text(kicker).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink2), style.Grow(1))
			if cu.inspectorMode == "view" {
				s.consoleGhostBtn("cal-insp-toedit", s.tr("编辑", "Edit"), func() {
					s.openEditCalendarEventInspector(ve, cu, ev)
				})
			}
			if !inDialog {
				s.consoleGhostBtn("cal-insp-close", "×", func() {
					cu.selectedEventID = ""
					cu.inspectorMode = ""
					s.invalidate()
				})
			}
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		if cu.inspectorMode == "edit" {
			s.renderConsoleCalendarEventFormCard(ve, cu, now, true)
			return
		}

		// Detail View Mode
		tSt := style.Of(style.FontSize(17.5), style.FontWeight(700), style.LineHeight(1.32), style.TextColor(theme.Ink))
		if ev.Completed {
			tSt = style.Of(tSt, style.TextColor(theme.Ink3), style.Strikethrough(true))
		}
		ui.Text(ev.Title).Style(tSt)

		ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
			s.consolePill(catLbl, pal.Container, pal.OnContainer)
			if ev.Completed {
				s.consolePill(s.tr("已完成", "Completed"), theme.OkBg, theme.OkFg)
			} else {
				s.consolePill(s.tr("待完成", "Scheduled"), theme.SurfaceContainer, theme.Ink2)
			}
			if len(myConflicts) > 0 {
				s.consolePill(s.tr("时间重叠", "Overlap"), theme.ErrBg, theme.ErrFg)
			}
		})

		// Structured Detail Rows
		detailRow := func(icon *ui.SVG, primary, secondary string) {
			ui.Row().Style(style.Gap(10), style.Align(style.Start)).Children(func() {
				ui.Icon(icon).Style(style.FontSize(14), style.TextColor(theme.Ink3), style.Margin(2, 0, 0, 0), style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(primary).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					if secondary != "" {
						ui.Text(secondary).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
					}
				})
			})
		}

		if ev.AllDay {
			detailRow(lucide.Clock(), ev.StartAt.Format("2006-01-02"), s.tr("全天日程", "All-day event"))
		} else {
			dur := formatEventDurationText(s, ev.StartAt, ev.EndAt)
			detailRow(lucide.Clock(),
				ev.StartAt.Format("2006-01-02"),
				fmt.Sprintf("%s – %s · %s", ev.StartAt.Format("15:04"), ev.EndAt.Format("15:04"), dur),
			)
		}

		detailRow(lucide.Bell(),
			apps.FormatRemindOffsets(ev.RemindBeforeMins, s.isZH()),
			s.tr("关联系统提醒，改期或完成后自动同步", "Synced with Reminders automatically"),
		)

		if ev.Location != "" {
			detailRow(lucide.Pin(), ev.Location, "")
		}
		if ev.Notes != "" {
			detailRow(lucide.FileText(), s.tr("备注", "Notes"), ev.Notes)
		}

		if len(myConflicts) > 0 {
			ui.Column().Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(5),
				style.Background(theme.ErrBg), style.BorderWidth(1), style.BorderColor(theme.ErrFg.Alpha(0.3)),
			).Children(func() {
				ui.Text(s.tr("与以下日程时间重叠", "Overlaps with")).
					Style(style.FontSize(11.5), style.FontWeight(700), style.TextColor(theme.ErrFg))
				for _, cf := range myConflicts {
					other := cf.EventB
					if other.ID == ev.ID {
						other = cf.EventA
					}
					ui.Column().Key("insp-cf-"+other.ID).Style(
						style.Padding(4, 6), style.Radius(6), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(other.Title).Children(func() {
						ui.Text(other.Title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(fmt.Sprintf("%s–%s · %d 分钟", other.StartAt.Format("15:04"), other.EndAt.Format("15:04"), cf.OverlapMins)).
							Style(style.FontSize(11), style.TextColor(theme.ErrFg))
					}).OnClick(func() {
						s.openViewCalendarEventInspector(cu, other)
					})
				}
			})
		}

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		// Inspector Footer Actions
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			doneLbl := s.tr("标记已完成", "Mark Completed")
			if ev.Completed {
				doneLbl = s.tr("恢复未完成", "Reopen")
			}
			s.consoleQuietBtn("cal-insp-done", doneLbl, func() {
				if s.data != nil && s.data.Calendar != nil {
					_, _ = s.data.Calendar.SetCompleted(ev.ID, !ev.Completed)
					s.invalidate()
				}
			})
			s.consoleQuietBtn("cal-insp-mktodo", s.tr("+ 关联待办", "+ Linked Todo"), func() {
				if s.data != nil && s.data.Todos != nil {
					st := ev.StartAt
					if added, _, err := s.data.Todos.Add(apps.NewTodo{
						Title:   s.tr("准备：", "Prep: ") + ev.Title,
						Due:     &st,
						DueTime: !ev.AllDay,
					}); err == nil && len(added) > 0 {
						_ = s.data.Calendar.LinkTodo(ev.ID, added[0].ID)
						s.viewsSetNotice(s.tr("已生成关联待办：", "Created linked todo: ") + added[0].Title)
					}
				}
			})
			ui.Spacer()
			delLbl := s.tr("删除", "Delete")
			if armed {
				delLbl = s.tr("确认删除", "Confirm")
			}
			s.consoleGhostBtn("cal-insp-del", delLbl, func() {
				if !armed {
					cu.armedEventDelID = ev.ID
					s.invalidate()
					return
				}
				cu.armedEventDelID = ""
				if s.data != nil && s.data.Calendar != nil {
					_, _ = s.data.Calendar.Delete([]string{ev.ID})
					cu.selectedEventID = ""
					cu.inspectorMode = ""
					s.invalidate()
				}
			})
		})
	})
}

// ==================== TAB 2: LANOFFICE TASKS CENTER (待办清单) ====================

func (s *Shell) renderConsoleCalendarTasksTab(cu *consoleCalUIState, allTodos []apps.Todo, now time.Time) {
	accent := s.consoleAccent()
	endOfToday := startOfLocalDay(now).AddDate(0, 0, 1)

	if cu.taskFilter == "" {
		cu.taskFilter = "open"
	}
	if cu.quickTaskPrio == "" {
		cu.quickTaskPrio = "medium"
	}

	var filtered []apps.Todo
	for _, td := range allTodos {
		switch cu.taskFilter {
		case "open":
			if !td.Done {
				filtered = append(filtered, td)
			}
		case "done":
			if td.Done {
				filtered = append(filtered, td)
			}
		case "high":
			if !td.Done && td.Priority == "high" {
				filtered = append(filtered, td)
			}
		case "today":
			if !td.Done && td.Due != nil && td.Due.Before(endOfToday) {
				filtered = append(filtered, td)
			}
		default:
			filtered = append(filtered, td)
		}
	}

	addQuickTodo := func() {
		title := strings.TrimSpace(s.strSig("console:cal:qt", &cu.quickTaskText).Peek())
		dueRaw := strings.TrimSpace(s.strSig("console:cal:qtdue", &cu.quickTaskDue).Peek())
		if title == "" || s.data == nil || s.data.Todos == nil {
			return
		}
		var duePtr *time.Time
		hasTime := false
		for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
			if dt, err := time.ParseInLocation(layout, dueRaw, now.Location()); err == nil {
				duePtr = &dt
				hasTime = layout != "2006-01-02"
				break
			}
		}
		added, _, err := s.data.Todos.Add(apps.NewTodo{
			Title:   title,
			Due:     duePtr,
			DueTime: hasTime,
		})
		if err == nil && len(added) > 0 && cu.quickTaskPrio != "" {
			_, _ = s.data.Todos.SetScheduleMeta(added[0].ID, nil, duePtr, "", cu.quickTaskPrio, nil)
		}
		s.setStr("console:cal:qt", &cu.quickTaskText, "")
		s.setStr("console:cal:qtdue", &cu.quickTaskDue, "")
		s.invalidate()
	}

	s.consoleCard("cal-tasks-center", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(200), style.Gap(2)).Children(func() {
				ui.Text(s.tr("待办与行动清单", "Tasks & Action Items")).Style(style.FontSize(16), style.FontWeight(700), style.TextColor(theme.Ink))
				ui.Text(s.tr("日常对话记录的跟进事项、日程关联待办与会议纪要提取的行动项统一汇聚于此。", "Unified tasks from chats, linked calendar events, and meeting minutes.")).
					Style(style.FontSize(12), style.TextColor(theme.Ink3))
			})

			filters := []struct{ id, lbl string }{
				{"open", s.tr("待完成", "Pending")},
				{"today", s.tr("今日与逾期", "Today & Overdue")},
				{"high", s.tr("高优先级", "High Priority")},
				{"done", s.tr("已完成", "Completed")},
			}
			fIdx := 0
			for i, f := range filters {
				if f.id == cu.taskFilter {
					fIdx = i
					break
				}
			}
			s.consoleSegmented("cal-tf-seg", []string{filters[0].lbl, filters[1].lbl, filters[2].lbl, filters[3].lbl}, fIdx, func(i int) {
				cu.taskFilter = filters[i].id
				s.invalidate()
			})
		})

		// Quick Task Add Bar
		ui.Row().Key("cal-qt-bar").Style(
			style.Width(style.Fill), style.Padding(8, 10), style.Radius(12), style.Gap(8), style.Align(style.Center), style.Wrap(true),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			s.bindInput("console:cal:qt", &cu.quickTaskText, nil).
				Placeholder(s.tr("输入待办事项，按回车快速添加…", "Add a task or follow-up item (Enter to save)…")).
				OnSubmit(addQuickTodo).Key("cal-qt-in").Style(style.Grow(1), style.MinWidth(200), s.consoleInputStyle())
			s.bindInput("console:cal:qtdue", &cu.quickTaskDue, nil).
				Placeholder("YYYY-MM-DD 17:00").
				OnSubmit(addQuickTodo).Key("cal-qt-due").Style(style.Width(150), s.consoleInputStyle())
			for _, pr := range []struct{ id, lbl string }{
				{"high", s.tr("高优", "High")},
				{"medium", s.tr("普通", "Normal")},
				{"low", s.tr("低优", "Low")},
			} {
				pr := pr
				act := cu.quickTaskPrio == pr.id
				bg, fg := theme.Surface, theme.Ink2
				if act {
					bg, fg = accent.Container, accent.OnContainer
				}
				ui.Row().Key("cal-qt-pr-"+pr.id).Style(
					style.Height(28), style.Padding(0, 10), style.Radius(999), style.Align(style.Center),
					style.Background(bg), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(pr.lbl).Children(func() {
					ui.Text(pr.lbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg))
				}).OnClick(func() {
					cu.quickTaskPrio = pr.id
					s.invalidate()
				})
			}
			s.consolePrimaryBtn("cal-qt-save", s.tr("添加待办", "Add Task"), addQuickTodo)
		})

		if len(filtered) == 0 {
			ui.Box().Style(style.Padding(20, 12)).Children(func() {
				ui.Text(s.tr("当前筛选条件下暂无待办事项。", "No tasks match the current filter.")).
					Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			})
			return
		}

		for _, td := range filtered {
			s.renderLanOfficeAgendaTodoRow(td, now)
		}
	})
}

// ==================== TAB 3: CLOUD-ASR MEETINGS & AI MINUTES (会议纪要 · 零本地语音模型) ====================

func (cu *consoleCalUIState) isRecording() bool {
	cu.recMu.Lock()
	defer cu.recMu.Unlock()
	return cu.recActive
}

func (s *Shell) callMeetingHostLLM(ctx context.Context, system, prompt string) (string, error) {
	broker := s.ModelBroker()
	if broker == nil {
		return "", errors.New("大模型服务尚未初始化")
	}
	deadline, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	caller := modelbroker.Caller{
		ModuleID:        "builtin-meetings",
		CallerKind:      "native",
		AllowedTiers:    []modelbroker.Tier{modelbroker.TierDefault, modelbroker.TierFast},
		MaxOutputTokens: 2048,
	}
	resp, err := broker.Complete(deadline, caller, modelbroker.ChatRequest{
		Tier:            modelbroker.TierDefault,
		System:          system,
		Messages:        []modelbroker.Message{{Role: "user", Content: prompt}},
		MaxOutputTokens: 2048,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.Text), nil
}

func (s *Shell) triggerMeetingMinutesGeneration(cu *consoleCalUIState, meetingID string) {
	if s.data == nil || s.data.Meetings == nil || meetingID == "" {
		return
	}
	cu.minutesBusy = true
	s.invalidate()
	go func(mid string) {
		_, err := s.data.Meetings.GenerateMinutesWithLLM(context.Background(), mid, s.callMeetingHostLLM)
		s.onMain(func() {
			cu.minutesBusy = false
			if err != nil {
				s.viewsSetNotice(err.Error())
			} else {
				cu.mtgSubTab = "minutes"
				s.consoleToast(s.tr("会议纪要与行动项已生成", "Meeting minutes generated"))
			}
			s.invalidate()
		})
	}(meetingID)
}

func (s *Shell) importMeetingAudioPath(cu *consoleCalUIState, audioPath string) {
	audioPath = strings.TrimSpace(audioPath)
	if audioPath == "" || s.data == nil || s.data.Meetings == nil {
		return
	}
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	asrCfg := s.effectiveSpeechASRConfig(st)
	if !asrCfg.IsConfigured() {
		s.viewsSetNotice(s.tr("请先在「设置 → 模型 → 服务商与认证 → 语音识别与流式转写」中配置语音识别模型", "Please configure a Speech Recognition model in Provider Settings first"))
		return
	}

	baseTitle := strings.TrimSuffix(filepath.Base(audioPath), filepath.Ext(audioPath))
	rec, err := s.data.Meetings.Create(baseTitle, "upload")
	if err != nil {
		s.viewsSetNotice(err.Error())
		return
	}
	cu.selectedMeetingID = rec.ID
	cu.mtgSubTab = "transcript"
	cu.uploadBusy = true
	cu.audioPathOpen = false
	s.invalidate()

	go func(mid, path string, cfg apps.SpeechASRConfig) {
		_, tErr := s.data.Meetings.TranscribeAudioFile(context.Background(), mid, path, cfg)
		if tErr == nil {
			_, _ = s.data.Meetings.GenerateMinutesWithLLM(context.Background(), mid, s.callMeetingHostLLM)
		}
		s.onMain(func() {
			cu.uploadBusy = false
			if tErr != nil {
				s.viewsSetNotice(tErr.Error())
			} else {
				cu.mtgSubTab = "minutes"
				s.consoleToast(s.tr("录音转写与智能会议纪要已完成", "Audio transcribed & minutes ready"))
			}
			s.invalidate()
		})
	}(rec.ID, audioPath, asrCfg)
}

// startLiveMeetingRecording records 10-second WAV slices using system ffmpeg (when available)
// and streams each slice immediately to the configured Streaming Speech Recognition Model.
func (s *Shell) startLiveMeetingRecording(cu *consoleCalUIState) {
	if cu.isRecording() || s.data == nil || s.data.Meetings == nil {
		return
	}
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	asrCfg := s.effectiveSpeechASRConfig(st)
	if !asrCfg.IsConfigured() {
		s.OpenSpeechASRProviderSettings(cViewCalendar)
		s.consoleToast(s.tr("请先配置语音识别 / 流式语音识别模型", "Configure Speech Recognition / Streaming ASR model first"))
		return
	}
	ffmpegBin, lookErr := exec.LookPath("ffmpeg")
	if lookErr != nil {
		cu.audioPathOpen = true
		s.viewsSetNotice(s.tr("未检测到系统麦克风采集工具 ffmpeg；请直接点击「上传录音文件」或「新建空白纪要」转写。", "ffmpeg not found for live mic capture; use Upload Audio File instead."))
		s.invalidate()
		return
	}

	rec, err := s.data.Meetings.Create("", "recording")
	if err != nil {
		s.viewsSetNotice(err.Error())
		return
	}
	tmpDir, err := os.MkdirTemp("", "agentlite-mtg-"+rec.ID+"-")
	if err != nil {
		s.viewsSetNotice(err.Error())
		return
	}
	ctx, cancel := context.WithCancel(context.Background())

	var args []string
	switch runtime.GOOS {
	case "darwin":
		args = []string{"-nostdin", "-loglevel", "error", "-f", "avfoundation", "-i", ":0", "-ac", "1", "-ar", "16000", "-f", "segment", "-segment_time", "10", filepath.Join(tmpDir, "seg_%04d.wav")}
	case "linux":
		args = []string{"-nostdin", "-loglevel", "error", "-f", "pulse", "-i", "default", "-ac", "1", "-ar", "16000", "-f", "segment", "-segment_time", "10", filepath.Join(tmpDir, "seg_%04d.wav")}
	default:
		_ = os.RemoveAll(tmpDir)
		cancel()
		cu.audioPathOpen = true
		s.viewsSetNotice(s.tr("当前系统请使用「上传录音文件」进行云端语音识别。", "Please use Upload Audio File on this OS."))
		return
	}

	cmd := exec.CommandContext(ctx, ffmpegBin, args...)
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(tmpDir)
		cancel()
		s.data.Meetings.SetStatus(rec.ID, "error", err.Error())
		s.viewsSetNotice(err.Error())
		return
	}

	cu.recMu.Lock()
	cu.recActive = true
	cu.recMeetingID = rec.ID
	cu.recStartedAt = time.Now()
	cu.recChunksSent = 0
	cu.recCancel = cancel
	cu.recTmpDir = tmpDir
	cu.recMu.Unlock()

	cu.selectedMeetingID = rec.ID
	cu.mtgSubTab = "transcript"
	s.invalidate()

	go func(mid, dir string, cfg apps.SpeechASRConfig) {
		defer func() {
			_ = cmd.Wait()
			_ = os.RemoveAll(dir)
		}()
		processed := map[string]bool{}
		seq := 0
		flushReadyChunks := func(finalPass bool) {
			entries, _ := os.ReadDir(dir)
			var names []string
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".wav") {
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			limit := len(names)
			if !finalPass && limit > 0 {
				limit-- // last file is still being written by ffmpeg segmenter
			}
			for i := 0; i < limit; i++ {
				nm := names[i]
				if processed[nm] {
					continue
				}
				raw, rErr := os.ReadFile(filepath.Join(dir, nm))
				if rErr != nil || len(raw) < 512 {
					continue
				}
				processed[nm] = true
				seq++
				_, _ = s.data.Meetings.TranscribeStreamingChunk(context.Background(), mid, seq, raw, ".wav", float64((seq-1)*10), 10.0, cfg)
				cu.recMu.Lock()
				cu.recChunksSent = seq
				cu.recMu.Unlock()
				s.onMain(func() { s.invalidate() })
			}
		}

		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				time.Sleep(350 * time.Millisecond)
				flushReadyChunks(true)
				s.onMain(func() {
					s.triggerMeetingMinutesGeneration(cu, mid)
				})
				return
			case <-ticker.C:
				flushReadyChunks(false)
			}
		}
	}(rec.ID, tmpDir, asrCfg)
}

func (s *Shell) finishLiveMeetingRecording(cu *consoleCalUIState) {
	cu.recMu.Lock()
	cancel := cu.recCancel
	mid := cu.recMeetingID
	cu.recActive = false
	cu.recCancel = nil
	cu.recMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if mid != "" && s.data != nil && s.data.Meetings != nil {
		s.data.Meetings.SetStatus(mid, "summarizing", "")
	}
	s.invalidate()
}

func (s *Shell) renderConsoleCalendarMeetingsTab(cu *consoleCalUIState, meetings []apps.MeetingRecord, now time.Time) {
	_ = now
	accent := s.consoleAccent()
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	asrCfg := s.effectiveSpeechASRConfig(st)
	asrReady := asrCfg.IsConfigured()

	if cu.selectedMeetingID == "" && len(meetings) > 0 {
		cu.selectedMeetingID = meetings[0].ID
	}
	var curMtg *apps.MeetingRecord
	var curSegs []apps.MeetingSegment
	if cu.selectedMeetingID != "" && s.data != nil && s.data.Meetings != nil {
		if rec, segs, ok := s.data.Meetings.Get(cu.selectedMeetingID); ok {
			curMtg = &rec
			curSegs = segs
		} else {
			cu.selectedMeetingID = ""
		}
	}

	// 1. Cloud Speech Recognition & Streaming ASR Banner (zero local model!)
	ui.Row().Key("cal-mtg-asr-banner").Style(
		style.Width(style.Fill), style.Padding(10, 14), style.Radius(13),
		style.Align(style.Center), style.Gap(10), style.Wrap(true),
		style.Background(func() style.Color {
			if asrReady {
				return theme.SurfaceLow
			}
			return theme.WaitBg
		}()),
		style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		if asrReady {
			ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(theme.OkFg), style.NoShrink(true))
			summary := fmt.Sprintf(
				s.tr("云端语音识别已就绪 · 识别模型: %s · 流式模型: %s（零本地离线模型占用）",
					"Cloud ASR Ready · Batch: %s · Streaming: %s (zero local model)"),
				asrCfg.EffectiveBatchModel(), asrCfg.EffectiveStreamingModel(),
			)
			ui.Text(summary).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
			s.consoleQuietBtn("cal-mtg-asr-cfg", s.tr("切换语音模型", "ASR Settings"), func() {
				s.OpenSpeechASRProviderSettings(cViewCalendar)
			})
		} else {
			ui.Icon(lucide.Sparkles()).Style(style.FontSize(15), style.TextColor(theme.WaitFg), style.NoShrink(true))
			ui.Text(s.tr("尚未配置语音识别 / 流式语音识别模型（已取消本地大型离线模型，直接在服务商中配置云端语音 API 即可使用录音转写）",
				"No Speech Recognition / Streaming ASR model configured yet (configure a cloud ASR model in Providers — zero local download).")).
				Style(style.FontSize(12), style.FontWeight(550), style.TextColor(theme.WaitFg), style.Grow(1))
			s.consolePrimaryBtn("cal-mtg-goto-asr", s.tr("去配置语音识别模型 →", "Configure ASR Model →"), func() {
				s.OpenSpeechASRProviderSettings(cViewCalendar)
			})
		}
	})

	// Audio file path: a compact dialog over the page, the meetings do not move.
	if cu.audioPathOpen {
		closeAudioPath := func() {
			cu.audioPathOpen = false
			s.invalidate()
		}
		s.consoleModalDialog("cal-mtg-audio-path-card", s.tr("导入本地会议录音文件", "Import Audio Recording File"),
			s.tr("支持 .wav / .mp3 / .m4a / .webm / .ogg / .flac", "Supports .wav / .mp3 / .m4a / .webm / .ogg / .flac"),
			460, closeAudioPath, func() {
				submitPath := func() {
					p := strings.TrimSpace(s.strSig("console:mtg:path", &cu.audioPathDraft).Peek())
					if p != "" {
						s.importMeetingAudioPath(cu, p)
					}
				}
				s.bindInput("console:mtg:path", &cu.audioPathDraft, nil).
					Placeholder("/path/to/meeting.m4a").
					OnSubmit(submitPath).Key("cal-mtg-path-in").Style(style.Width(style.Fill), s.consoleInputStyle())
				modalFooter(func() {
					s.consoleQuietBtn("cal-mtg-path-cancel", s.tr("取消", "Cancel"), closeAudioPath)
					s.consolePrimaryBtn("cal-mtg-path-go", s.tr("开始云端转写并生成纪要", "Transcribe & Summarize"), submitPath)
				})
			})
	}

	pickOrOpenAudio := func() {
		if s.panel != nil {
			go func() {
				paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
					Parent: mygo.FocusedWindow(),
					Title:  s.tr("选择会议录音文件", "Select Meeting Audio File"),
				})
				s.onMain(func() {
					if err == nil && len(paths) > 0 && strings.TrimSpace(paths[0]) != "" {
						s.importMeetingAudioPath(cu, paths[0])
						return
					}
					cu.audioPathOpen = true
					s.invalidate()
				})
			}()
			return
		}
		cu.audioPathOpen = true
		s.invalidate()
	}

	// 2. Two-Pane LanOffice Meetings Workspace: [Left Meetings List] + [Right Minutes & Q&A Split]
	// A compact card has one column: the list, then the selected meeting.
	compact := s.isCompactCalendarCard()
	listW := style.Of(style.Width(260))
	if compact {
		listW = style.Of(style.Width(style.Fill))
	}
	ui.Row().Key("cal-mtg-workspace").Style(
		style.Width(style.Fill), style.Gap(14), style.Align(style.Start), style.Wrap(compact),
	).Children(func() {
		// Left Meetings List Pane (260px)
		ui.Column().Key("cal-mtg-list-pane").Style(
			listW, style.NoShrink(true), style.Padding(12), style.Radius(14), style.Gap(10),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				if cu.isRecording() {
					s.consolePrimaryBtn("cal-mtg-stop-btn", s.tr("结束录音", "Stop"), func() {
						s.finishLiveMeetingRecording(cu)
					})
				} else {
					s.consolePrimaryBtn("cal-mtg-rec-btn", s.tr("分段流式录音", "Live Record"), func() {
						s.startLiveMeetingRecording(cu)
					})
				}
				s.consoleQuietBtn("cal-mtg-up-btn", s.tr("上传录音", "Upload Audio"), pickOrOpenAudio)
			})
			s.consoleGhostBtn("cal-mtg-new-blank", s.tr("+ 新建空白纪要 / 录入逐字稿", "+ New Blank Transcript"), func() {
				if s.data != nil && s.data.Meetings != nil {
					if rec, err := s.data.Meetings.Create("", "manual"); err == nil {
						s.data.Meetings.SetStatus(rec.ID, "ready", "")
						cu.selectedMeetingID = rec.ID
						cu.mtgSubTab = "transcript"
						s.invalidate()
					}
				}
			})

			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

			if len(meetings) == 0 {
				ui.Text(s.tr("暂无会议记录。支持实时分段流式语音识别、录音文件上传转写与 AI 会议纪要问答。",
					"No meetings yet. Record with streaming ASR or upload an audio file.")).
					Style(style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink3))
			} else {
				for _, m := range meetings {
					m := m
					act := curMtg != nil && curMtg.ID == m.ID
					bg, borderC := theme.Surface, theme.Line
					if act {
						bg, borderC = accent.Container.Alpha(0.45), accent.Primary
					}
					ui.Column().Key("cal-mtg-card-"+m.ID).Style(
						style.Width(style.Fill), style.Padding(9, 11), style.Radius(11), style.Gap(4),
						style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(m.Title).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
							ui.Text(m.Title).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
							stTxt, stBg, stFg := s.meetingStatusPillMeta(m.Status)
							s.consolePill(stTxt, stBg, stFg)
						})
						meta := m.StartedAt.Format("01-02 15:04")
						if m.SegmentCount > 0 {
							meta += fmt.Sprintf(s.tr(" · %d 段发言", " · %d segs"), m.SegmentCount)
						}
						ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						cu.selectedMeetingID = m.ID
						s.invalidate()
					})
				}
			}
		})

		// Right Detail & Q&A Split Workspace
		if curMtg == nil {
			s.consoleCard("cal-mtg-empty-right", func() {
				ui.Column().Style(style.Padding(28, 20), style.Align(style.Center), style.Gap(10)).Children(func() {
					ui.Text(s.tr("云端语音转写与智能会议纪要", "Cloud Speech ASR & AI Meeting Minutes")).
						Style(style.FontSize(16.5), style.FontWeight(700), style.TextColor(theme.Ink))
					ui.Text(s.tr("实时录音每 10 秒分段送往「流式语音识别模型」增量出稿；上传录音走「语音识别模型」全量转写；会议结束后自动提炼结构化纪要、提取待办事项并支持页内追问。",
						"Live recording streams 10s slices via your Streaming ASR model; uploaded files use your Speech Recognition model, followed by structured AI minutes and Q&A.")).
						Style(style.FontSize(12.5), style.LineHeight(1.6), style.TextColor(theme.Ink3))
					ui.Row().Style(style.Gap(8)).Children(func() {
						if !asrReady {
							s.consolePrimaryBtn("cal-mtg-empty-cfg", s.tr("配置语音识别模型", "Configure ASR Models"), func() {
								s.OpenSpeechASRProviderSettings(cViewCalendar)
							})
						} else {
							s.consolePrimaryBtn("cal-mtg-empty-rec", s.tr("开始分段流式录音", "Start Live Recording"), func() {
								s.startLiveMeetingRecording(cu)
							})
						}
						s.consoleQuietBtn("cal-mtg-empty-up", s.tr("上传录音文件", "Upload Audio"), pickOrOpenAudio)
					})
				})
			})
			return
		}

		s.renderSelectedMeetingDetailPane(cu, *curMtg, curSegs)
	})
}

func (s *Shell) meetingStatusPillMeta(status string) (string, style.Color, style.Color) {
	switch status {
	case "recording":
		return s.tr("录音中", "Recording"), theme.ErrBg, theme.ErrFg
	case "transcribing":
		return s.tr("云端转写中", "Transcribing"), theme.SurfaceContainer, theme.Ink2
	case "summarizing":
		return s.tr("整理纪要中", "Summarizing"), theme.SurfaceContainer, theme.Ink2
	case "error":
		return s.tr("需关注", "Attention"), theme.ErrBg, theme.ErrFg
	default:
		return s.tr("已就绪", "Ready"), theme.OkBg, theme.OkFg
	}
}

func (s *Shell) renderSelectedMeetingDetailPane(cu *consoleCalUIState, mtg apps.MeetingRecord, segs []apps.MeetingSegment) {
	accent := s.consoleAccent()
	armed := cu.armedMtgDelID == mtg.ID
	isLiveThis := cu.isRecording() && cu.recMeetingID == mtg.ID

	ui.Column().Key("cal-mtg-detail-"+mtg.ID).Style(
		style.Grow(1), style.MinWidth(0), style.Gap(12),
	).Children(func() {
		// Top Meeting Header Card
		s.consoleCard("cal-mtg-head-"+mtg.ID, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(200), style.Gap(3)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
						ui.Text(mtg.Title).Style(style.FontSize(17), style.FontWeight(700), style.TextColor(theme.Ink))
						stTxt, stBg, stFg := s.meetingStatusPillMeta(mtg.Status)
						s.consolePill(stTxt, stBg, stFg)
						if mtg.ASRModelUsed != "" {
							s.consolePill("ASR: "+mtg.ASRModelUsed, accent.Container, accent.OnContainer)
						}
					})
					meta := mtg.StartedAt.Format("2006-01-02 15:04")
					if mtg.DurationSec > 0 {
						meta += " · " + s.tr("时长 ", "Duration ") + apps.FormatMeetingTimestamp(mtg.DurationSec)
					}
					meta += fmt.Sprintf(s.tr(" · %d 段发言", " · %d segments"), len(segs))
					ui.Text(meta).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})

				if isLiveThis {
					s.consolePrimaryBtn("cal-mtg-finish-"+mtg.ID, s.tr("结束会议并生成纪要", "Finish & Generate Minutes"), func() {
						s.finishLiveMeetingRecording(cu)
					})
				} else {
					if len(segs) > 0 {
						regenLbl := s.tr("✦ 生成 / 更新纪要", "✦ Generate Minutes")
						if cu.minutesBusy {
							regenLbl = s.tr("整理纪要中…", "Summarizing…")
						}
						s.consoleTintedBtn("cal-mtg-regen-"+mtg.ID, regenLbl, func() {
							if !cu.minutesBusy {
								s.triggerMeetingMinutesGeneration(cu, mtg.ID)
							}
						})
					}
					delLbl := s.tr("删除", "Delete")
					if armed {
						delLbl = s.tr("确认删除", "Confirm")
					}
					s.consoleGhostBtn("cal-mtg-del-"+mtg.ID, delLbl, func() {
						if !armed {
							cu.armedMtgDelID = mtg.ID
							s.invalidate()
							return
						}
						cu.armedMtgDelID = ""
						if s.data != nil && s.data.Meetings != nil {
							_ = s.data.Meetings.Delete(mtg.ID)
							cu.selectedMeetingID = ""
							s.invalidate()
						}
					})
				}
			})

			if mtg.ASRError != "" {
				ui.Text("⚠ "+mtg.ASRError).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
			}
		})

		// Split Workspace: Left [智能会议纪要 | 发言逐字稿] + Right [针对本次会议提问]
		ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Start)).Children(func() {
			// Left Content Column
			ui.Column().Style(
				style.Grow(1), style.MinWidth(0), style.Padding(14, 16), style.Radius(14), style.Gap(12),
				style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				subIdx := 0
				if cu.mtgSubTab == "transcript" {
					subIdx = 1
				}
				s.consoleSegmented("cal-mtg-subtab", []string{
					s.tr("✦ 智能会议纪要", "✦ AI Minutes"),
					fmt.Sprintf(s.tr("发言逐字稿 (%d)", "Transcript (%d)"), len(segs)),
				}, subIdx, func(i int) {
					if i == 0 {
						cu.mtgSubTab = "minutes"
					} else {
						cu.mtgSubTab = "transcript"
					}
					s.invalidate()
				})

				if cu.mtgSubTab == "minutes" {
					if mtg.MinutesMD == "" {
						msg := s.tr("暂无会议纪要。录入或上传语音转写后，点击右上角「✦ 生成 / 更新纪要」即可自动提炼结构化大纲与待办。",
							"No minutes generated yet. Record or upload audio, then click 'Generate Minutes'.")
						if cu.minutesBusy || mtg.Status == "summarizing" {
							msg = s.tr("正在根据发言逐字稿提炼结构化会议纪要与行动项…", "Generating structured meeting minutes & action items…")
						}
						ui.Text(msg).Style(style.FontSize(12.5), style.LineHeight(1.6), style.TextColor(theme.Ink3), style.Padding(12, 0))
					} else {
						s.renderFeedMarkdownBody(mtg.MinutesMD)
					}

					// Extracted Action Items Box (+ 加入待办)
					if len(mtg.ActionItems) > 0 {
						ui.Column().Key("cal-mtg-actions").Style(
							style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(8),
							style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							ui.Text(fmt.Sprintf(s.tr("☑️ 纪要提取的待办事项 (%d)", "☑️ Extracted Action Items (%d)"), len(mtg.ActionItems))).
								Style(style.FontSize(12.5), style.FontWeight(700), style.TextColor(theme.Ink2))
							for idx, act := range mtg.ActionItems {
								idx, act := idx, act
								ui.Row().Key(fmt.Sprintf("cal-mtg-act-%d", idx)).Style(
									style.Align(style.Center), style.Gap(8), style.Padding(4, 0),
								).Children(func() {
									ui.Text(act.Title).Style(style.FontSize(13), style.FontWeight(550), style.TextColor(theme.Ink), style.Grow(1))
									if act.Added {
										s.consolePill(s.tr("已加入待办", "Added"), theme.OkBg, theme.OkFg)
									} else {
										s.consoleTintedBtn(fmt.Sprintf("cal-mtg-addact-%d", idx), s.tr("+ 加入待办", "+ Add Todo"), func() {
											if s.data != nil && s.data.Meetings != nil {
												if td, err := s.data.Meetings.PromoteActionToTodo(mtg.ID, idx); err == nil {
													s.consoleToast(s.tr("已加入待办清单：", "Added to Tasks: ") + td.Title)
													s.invalidate()
												}
											}
										})
									}
								})
							}
						})
					}
				} else {
					// Transcript Segments + Manual Append Bar
					appendSeg := func() {
						txt := strings.TrimSpace(s.strSig("console:mtg:seg", &cu.manualSegDraft).Peek())
						if txt == "" || s.data == nil || s.data.Meetings == nil {
							return
						}
						startS := 0.0
						if len(segs) > 0 {
							startS = segs[len(segs)-1].EndSec
						}
						_ = s.data.Meetings.AppendSegment(mtg.ID, apps.MeetingSegment{
							StartSec: startS,
							EndSec:   startS + 10,
							Text:     txt,
						}, "manual")
						s.setStr("console:mtg:seg", &cu.manualSegDraft, "")
						s.invalidate()
					}
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						s.bindInput("console:mtg:seg", &cu.manualSegDraft, nil).
							Placeholder(s.tr("补充或粘贴一段会议发言文本（回车追加）…", "Append or paste transcript segment…")).
							OnSubmit(appendSeg).Key("cal-mtg-seg-in").Style(style.Grow(1), s.consoleInputStyle())
						s.consoleQuietBtn("cal-mtg-seg-add", s.tr("追加发言", "Append"), appendSeg)
					})

					if len(segs) == 0 {
						ui.Text(s.tr("等待语音识别转写段落… 实时录音每 10 秒自动通过流式语音模型识别追加一段。",
							"Waiting for transcript segments…")).
							Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.Padding(10, 0))
					} else {
						for _, sg := range segs {
							ui.Row().Key(fmt.Sprintf("cal-mtg-sg-%d", sg.Seq)).Style(
								style.Width(style.Fill), style.Padding(9, 11), style.Radius(10), style.Gap(10), style.Align(style.Start),
								style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
							).Children(func() {
								s.consolePill(apps.FormatMeetingTimestamp(sg.StartSec), accent.Container, accent.OnContainer)
								ui.Text(sg.Text).Style(style.FontSize(13), style.LineHeight(1.58), style.TextColor(theme.Ink), style.Grow(1))
							})
						}
					}
				}
			})

			// Right In-Page Meeting Q&A Column (针对本次会议提问)
			ui.Column().Key("cal-mtg-qa-col").Style(
				style.Width(316), style.NoShrink(true), style.Padding(14), style.Radius(14), style.Gap(10),
				style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Icon(lucide.Sparkles()).Style(style.FontSize(14), style.TextColor(accent.Primary))
					ui.Text(s.tr("针对本次会议提问", "Ask About This Meeting")).
						Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink))
				})

				askFn := func(q string) {
					q = strings.TrimSpace(q)
					if q == "" || cu.qaBusy || s.data == nil || s.data.Meetings == nil {
						return
					}
					cu.qaBusy = true
					s.setStr("console:mtg:qa", &cu.qaInputDraft, "")
					s.invalidate()
					go func(mid, question string) {
						_, _ = s.data.Meetings.AskQuestion(context.Background(), mid, question, s.callMeetingHostLLM)
						s.onMain(func() {
							cu.qaBusy = false
							s.invalidate()
						})
					}(mtg.ID, q)
				}

				if len(mtg.QA) == 0 {
					ui.Text(s.tr("可直接追问本次会议的决议细节、关键数字、各方表态或时间节点。",
						"Ask anything about decisions, numbers, deadlines, or statements in this meeting.")).
						Style(style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink3))
				} else {
					for _, turn := range mtg.QA {
						ui.Column().Key("cal-mqa-"+turn.ID).Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
							ui.Box().Style(
								style.Padding(7, 11), style.Radius(11),
								style.Background(accent.Primary),
							).Children(func() {
								ui.Text(turn.Question).Style(style.FontSize(12.5), style.LineHeight(1.45), style.TextColor(accent.OnPrimary))
							})
							ui.Column().Style(
								style.Width(style.Fill), style.Padding(9, 11), style.Radius(11), style.Gap(5),
								style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
							).Children(func() {
								switch turn.Status {
								case "pending":
									ui.Text(s.tr("✦ 正在检索会议纪要与原始发言…", "✦ Checking minutes & transcript…")).
										Style(style.FontSize(12), style.FontWeight(600), style.TextColor(accent.Primary))
								case "error":
									ui.Text(turn.Error).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
								default:
									ui.Text(turn.Answer).Style(style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink))
								}
								if len(turn.Citations) > 0 {
									ui.Row().Style(style.Gap(4), style.Wrap(true), style.Align(style.Center)).Children(func() {
										ui.Text(s.tr("引用:", "Refs:")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
										for _, ts := range turn.Citations {
											s.consolePill(ts, accent.Container, accent.OnContainer)
										}
									})
								}
							})
						})
					}
				}

				// Quick Preset Prompts
				ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
					for idx, pq := range []string{
						s.tr("总结核心决议", "Key decisions"),
						s.tr("列出时间节点", "Deadlines"),
						s.tr("有哪些风险与待办？", "Risks & actions"),
					} {
						pq := pq
						ui.Row().Key(fmt.Sprintf("cal-mqa-pre-%d", idx)).Style(
							style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
							style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(pq).Children(func() {
							ui.Text(pq).Style(style.FontSize(11), style.TextColor(theme.Ink2))
						}).OnClick(func() { askFn(pq) })
					}
				})

				// Q&A Composer
				submitQA := func() {
					askFn(s.strSig("console:mtg:qa", &cu.qaInputDraft).Peek())
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					s.bindInput("console:mtg:qa", &cu.qaInputDraft, nil).
						Placeholder(s.tr("输入关于本次会议的问题…", "Ask about this meeting…")).
						OnSubmit(submitQA).Key("cal-mqa-in").Style(style.Grow(1), s.consoleInputStyle())
					s.consolePrimaryBtn("cal-mqa-send", s.tr("提问", "Ask"), submitQA)
				})
			})
		})
	})
}
