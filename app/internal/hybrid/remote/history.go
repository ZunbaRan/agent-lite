package remote

import (
	"context"
	"fmt"

	"agentlite/internal/agent"
	"agentlite/internal/hybrid/wire"
)

// LoadHistory reads a whole thread and returns it as messages, with the
// number of its last event: a Backend started there continues seamlessly.
func LoadHistory(ctx context.Context, api API, threadID string) (msgs []agent.SessionMessage, last uint64, err error) {
	var all []wire.EventEnvelope
	for {
		events, end, _, err := api.Events(ctx, threadID, last, pageSize)
		if err != nil {
			return nil, 0, err
		}
		all = append(all, events...)
		if len(events) == 0 {
			break
		}
		last = events[len(events)-1].Seq
		if last >= end {
			break
		}
	}
	return Messages(all), last, nil
}

// Messages folds a thread's events into the messages a transcript shows.
func Messages(events []wire.EventEnvelope) []agent.SessionMessage {
	var out []agent.SessionMessage
	var cur *agent.SessionMessage // the assistant message being built
	var started int64
	flush := func(at int64) {
		if cur == nil {
			return
		}
		if cur.Text != "" || len(cur.Steps) > 0 {
			if started > 0 && at > started {
				cur.ElapsedMs = at - started
			}
			out = append(out, *cur)
		}
		cur = nil
	}
	reply := func(env wire.EventEnvelope) *agent.SessionMessage {
		if cur == nil {
			cur = &agent.SessionMessage{EntryID: fmt.Sprintf("ev-%d", env.Seq), Role: "assistant", Timestamp: env.At}
		}
		return cur
	}
	for _, env := range events {
		ev := env.Event
		switch ev.Kind {
		case agent.UserInput:
			flush(env.At)
			started = env.At
			out = append(out, agent.SessionMessage{EntryID: fmt.Sprintf("ev-%d", env.Seq), Role: "user", Text: ev.Text, Timestamp: env.At})
		case agent.TextDelta:
			reply(env).Text += ev.Text
		case agent.ThinkDelta:
			m := reply(env)
			if n := len(m.Steps); n > 0 && m.Steps[n-1].Kind == "think" {
				m.Steps[n-1].Text += ev.Text
			} else {
				m.Steps = append(m.Steps, agent.SessionStep{Kind: "think", Text: ev.Text, Timestamp: env.At})
			}
		case agent.ToolStart:
			m := reply(env)
			m.Steps = append(m.Steps, agent.SessionStep{Kind: "tool", Tool: ev.Tool, ToolID: ev.ToolID, Args: ev.Args, Timestamp: env.At})
		case agent.ToolEnd:
			if cur == nil {
				continue
			}
			for i := len(cur.Steps) - 1; i >= 0; i-- {
				if st := &cur.Steps[i]; st.Kind == "tool" && st.ToolID == ev.ToolID {
					st.Result, st.IsError = ev.Result, ev.IsError
					st.DurationMs = env.At - st.Timestamp
					break
				}
			}
		case agent.Error:
			m := reply(env)
			if m.Text != "" {
				m.Text += "\n\n"
			}
			m.Text += "⚠️ " + ev.Text
		case agent.TurnDone:
			flush(env.At)
		}
	}
	if len(events) > 0 {
		flush(events[len(events)-1].At)
	}
	return out
}
