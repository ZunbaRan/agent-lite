package shell

import (
	"fmt"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/card"
)

// scheduler fires reminders and finishes timers using an adaptive deadline
// sleep (1s when timers are running or a reminder is imminent, backing off to
// 10s when completely idle to minimize idle CPU wakeups on battery) plus an
// immediate non-blocking wake channel triggered when timers/reminders/schedules
// change so newly created short timers/reminders fire on time without 10s lag.
func (s *Shell) scheduler() {
	wakeCh := make(chan struct{}, 1)
	if s.data != nil {
		s.data.OnChange(func(app string) {
			switch app {
			case "timer", "reminder", "schedule":
				select {
				case wakeCh <- struct{}{}:
				default:
				}
			}
		})
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
		case <-wakeCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		if s.quitting {
			return
		}
		rems := s.data.Reminders.Due()
		tms := s.data.Timers.Due()
		var scheds []apps.ScheduledTask
		if s.data.Schedules != nil {
			scheds = s.data.Schedules.Due()
		}
		if len(rems) > 0 || len(tms) > 0 || len(scheds) > 0 {
			s.panel.Update(func() {
				for _, r := range rems {
					s.reminderFired(r)
				}
				for _, t := range tms {
					s.timerDone(t)
				}
				for _, sc := range scheds {
					s.scheduleFired(sc)
				}
				s.rankChips()
				s.refreshBadge()
				s.invalidate()
			})
		}
		if s.bgStore != nil {
			s.panel.Update(func() {
				s.checkBGWatchdog()
			})
		}
		s.maybeAutoCompileProjectsAsync()
		timer.Reset(s.nextScheduleWait())
	}
}

func (s *Shell) nextScheduleWait() time.Duration {
	now := s.data.Now()
	wait := 10 * time.Second
	if running := s.data.Timers.Running(); len(running) > 0 {
		for _, tm := range running {
			if tm.Paused {
				continue
			}
			if rem := tm.Remaining(now); rem <= 2*time.Second {
				return 500 * time.Millisecond
			}
			wait = time.Second
		}
	}
	for _, r := range s.data.Reminders.Upcoming() {
		if d := r.At.Sub(now); d <= 2*time.Second {
			return 500 * time.Millisecond
		} else if d < wait {
			wait = d
		}
	}
	if s.data.Schedules != nil {
		if next := s.data.Schedules.NextUpcoming(); next != nil {
			if d := next.Sub(now); d <= 2*time.Second {
				return 500 * time.Millisecond
			} else if d < wait {
				wait = d
			}
		}
	}
	if wait < 500*time.Millisecond {
		return 500 * time.Millisecond
	}
	return wait
}

func (s *Shell) reminderFired(r apps.Reminder) {
	s.bus.Publish(bus.Event{Name: "reminder:item:fired", Text: fmt.Sprintf("reminder %q went off", r.Text)})
	nmsg := s.notice(s.tr("提醒到了：", "Reminder: ")+r.Text, false)
	s.surfaceHITL(hitlNotice{
		ID:         "rem-" + r.ID,
		Title:      s.tr("定时提醒", "Reminder"),
		Body:       r.Text,
		Group:      "hitl-reminder",
		MsgID:      nmsg.id,
		TargetCard: "reminder:list",
		PopLite:    true,
	})
	s.usage.log("reminder_fired", nil)
}

func (s *Shell) timerDone(t apps.Timer) {
	title := t.Title() + " is done"
	body := apps.FormatClock(t.Length)
	s.usage.log("timer", map[string]any{"kind": string(t.Kind), "minutes": int(t.Length.Minutes()), "completed": true})
	s.bus.Publish(bus.Event{Name: "timer:item:done", Text: fmt.Sprintf("%s %q finished", t.Kind, t.Title())})
	switch t.Kind {
	case apps.KindFocus:
		title = s.tr("专注计时结束", "Focus session done")
		body = t.Title() + " · " + apps.FormatClock(t.Length)
		s.showCard(card.Card{
			Title:  "Focus done: " + t.Title(),
			Blocks: []card.Block{{Type: "markdown", Text: "Nice work. Want to log what you got done, or take a 5-minute break?"}},
			Actions: []card.Action{
				{ID: "log", Label: "Log what you did", Kind: "ask", Prompt: fmt.Sprintf("I just finished a %s focus session on %q. Ask me in one short line what I got done, then save it as a note that starts with \"Focus: %s\".", apps.FormatClock(t.Length), t.Title(), t.Title())},
				{ID: "break", Label: "5-min break", Kind: "ask", Prompt: "Start a 5-minute break timer labeled Break."},
			},
		})
	default:
		s.showCard(card.Card{Title: t.Title() + " is done", Blocks: []card.Block{{Type: "kv", Pairs: [][2]string{{"Length", apps.FormatClock(t.Length)}}}}})
	}
	s.surfaceHITL(hitlNotice{
		ID:         "tm-" + t.ID,
		Title:      title,
		Body:       body,
		Group:      "hitl-timer",
		MsgID:      s.chat.next,
		TargetCard: "timer:list",
		PopLite:    true,
	})
}

func (s *Shell) notify(id, title, body string) {
	s.sendLinkedNotification(hitlNotice{
		ID:    id,
		Title: title,
		Body:  body,
	})
}

// maybeBrief opens the Today card on the first panel open after 6:00, once
// a day, when there is something on it.
func (s *Shell) maybeBrief() {
	st := s.settings.get()
	now := s.data.Now()
	day := now.Format("2006-01-02")
	if !st.TodayBrief || st.BriefShown == day || now.Hour() < 6 || now.Hour() >= 12 {
		return
	}
	if s.data.Brief().Empty() {
		return
	}
	s.settings.update(func(x *Settings) { x.BriefShown = day })
	s.openFragment("today:brief", nil, "brief")
	s.usage.log("today_card", map[string]any{"which": "brief", "action": "shown"})
}
