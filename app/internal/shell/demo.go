package shell

import (
	"os"
	"time"

	"github.com/egoist/mygo"
)

// demo puts the app in a state at launch, for looking at it during
// development (AGENT_LITE_DEMO): "cards" opens three cards and the panel,
// "lite" the capsule over them, "stow" stows them, "group" piles them,
// "manage" opens Manage, "agent" shows the agent at work on the todos.
func (s *Shell) demo() {
	mode := os.Getenv("AGENT_LITE_DEMO")
	if mode == "" {
		return
	}
	go func() {
		time.Sleep(800 * time.Millisecond)
		mygo.RunOnMain(func() {
			for _, id := range []string{"todo:list", "note:list", "reminder:list"} {
				s.openFragment(id, nil, "user")
			}
			switch mode {
			case "cards":
				s.showPanel("ball")
			case "lite":
				s.showLite("ball")
			case "stow":
				s.stowAll()
			case "group":
				s.setArrange("group")
			case "manage":
				s.openManage()
			case "agent":
				s.showPanel("ball")
				w := &cardWork{verb: "adding", live: true, until: time.Now().Add(time.Hour)}
				s.work["todo"] = w
			}
			s.invalidate()
		})
	}()
}
