package agent

import (
	"strings"
	"sync"
)

// Fake is a scripted Backend. Reply decides what each prompt does; by
// default it echoes the prompt as text.
type Fake struct {
	mu      sync.Mutex
	events  chan Event
	status  Status
	Prompts []string
	// Reply runs for each prompt and returns the events to emit, before
	// the final TurnDone. It may block (a tool waiting for the user).
	Reply func(prompt string) []Event
	// PromptErr optionally returns an immediate error from Prompt (e.g. compaction busy).
	PromptErr func(prompt string) error
}

// NewFake returns a ready fake backend.
func NewFake() *Fake {
	return &Fake{events: make(chan Event, 256), status: Ready}
}

func (f *Fake) emit(e Event) { f.events <- e }

// PromptsCopy returns a race-safe snapshot of recorded prompts.
func (f *Fake) PromptsCopy() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.Prompts))
	copy(out, f.Prompts)
	return out
}

// Prompt records the prompt and plays the reply on a goroutine.
func (f *Fake) Prompt(text string) error {
	f.mu.Lock()
	perr := f.PromptErr
	f.mu.Unlock()
	if perr != nil {
		if err := perr(text); err != nil {
			return err
		}
	}
	f.mu.Lock()
	f.Prompts = append(f.Prompts, text)
	reply := f.Reply
	f.status = Busy
	f.mu.Unlock()
	go func() {
		f.emit(Event{Kind: StatusChg, Status: Busy})
		var evs []Event
		if reply != nil {
			evs = reply(text)
		} else {
			last := text
			if i := strings.LastIndex(text, "[/context]\n"); i >= 0 {
				last = text[i+len("[/context]\n"):]
			}
			evs = []Event{{Kind: TextDelta, Text: "You said: "}, {Kind: TextDelta, Text: last}}
		}
		for _, e := range evs {
			f.emit(e)
		}
		f.mu.Lock()
		f.status = Ready
		f.mu.Unlock()
		f.emit(Event{Kind: TurnDone})
		f.emit(Event{Kind: StatusChg, Status: Ready})
	}()
	return nil
}

func (f *Fake) Abort() error                          { return nil }
func (f *Fake) NewSession() error                     { return nil }
func (f *Fake) SetModel(model, thinking string) error { return nil }
func (f *Fake) Events() <-chan Event                  { return f.events }
func (f *Fake) Restart() error                        { return nil }
func (f *Fake) Close() error                          { return nil }

// Status reports the fake's state.
func (f *Fake) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}
