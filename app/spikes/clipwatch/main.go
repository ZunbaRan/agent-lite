//go:build darwin

// Command clipwatch is spike S10: poll the pasteboard change count, see the
// raw types (so concealed items can be skipped), read the front app, and
// measure what polling every 500 ms costs. Run with -bounds for the S9
// window-bounds check (no Screen Recording permission expected).
package main

import (
	"flag"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/objc"

	"agentlite/internal/macos"
)

var (
	bounds  = flag.Bool("bounds", false, "print other apps' window bounds")
	pid     = flag.Int("pid", 0, "with -bounds: only this process's windows, plus the front app")
	conceal = flag.String("conceal", "", "copy this text marked concealed, as a password manager does, and exit")
)

func cpu() time.Duration {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// writeConcealed puts text on the pasteboard the way password managers do:
// with the org.nspasteboard.ConcealedType marker.
func writeConceal(text string) { writeConcealed(text) }

func writeConcealed(text string) {
	sel := objc.RegisterName
	str := func(s string) objc.ID {
		b := append([]byte(s), 0)
		return objc.ID(objc.GetClass("NSString")).Send(sel("stringWithUTF8String:"), unsafe.Pointer(&b[0]))
	}
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(sel("new"))
	defer pool.Send(sel("drain"))
	pb := objc.ID(objc.GetClass("NSPasteboard")).Send(sel("generalPasteboard"))
	pb.Send(sel("clearContents"))
	pb.Send(sel("setString:forType:"), str(text), str("public.utf8-plain-text"))
	pb.Send(sel("setString:forType:"), str(""), str("org.nspasteboard.ConcealedType"))
}

func main() {
	flag.Parse()
	if *conceal != "" {
		writeConceal(*conceal)
		return
	}
	if *bounds {
		fs := macos.WindowBounds()
		named := 0
		for _, f := range fs {
			if f.HasName {
				named++
			}
		}
		fmt.Printf("windows=%d with_titles=%d\n", len(fs), named)
		if *pid != 0 {
			fmt.Println("front app:", macos.FrontAppBundleID())
		}
		shown := 0
		for _, f := range fs {
			if *pid != 0 && f.PID != *pid {
				continue
			}
			if shown++; shown > 12 {
				break
			}
			fmt.Printf("  #%d pid=%d layer=%d %.0f,%.0f %.0fx%.0f\n", f.Number, f.PID, f.Layer, f.X, f.Y, f.W, f.H)
		}
		fmt.Printf("desktop_level+1=%d normal=%d\n", macos.DesktopLevel(), macos.NormalLevel())
		return
	}

	fmt.Println("front app:", macos.FrontAppBundleID())
	start := macos.PasteboardChangeCount()
	fmt.Println("change count:", start)

	// 1) a normal copy
	exec.Command("sh", "-c", "printf 'spike S10 plain text' | pbcopy").Run()
	c1 := macos.PasteboardChangeCount()
	t1 := macos.PasteboardTypes()
	fmt.Printf("plain: count moved=%v types=%v\n", c1 != start, t1)

	// 2) a concealed copy
	writeConcealed("hunter2-not-a-real-password")
	c2 := macos.PasteboardChangeCount()
	t2 := macos.PasteboardTypes()
	concealed := false
	for _, t := range t2 {
		if strings.HasPrefix(t, "org.nspasteboard.") {
			concealed = true
		}
	}
	fmt.Printf("concealed: count moved=%v types=%v detected=%v\n", c2 != c1, t2, concealed)

	// Leave a harmless value on the clipboard.
	exec.Command("sh", "-c", "printf 'spike S10 done' | pbcopy").Run()

	// 3) cost of polling every 500 ms for 20 s
	cpu0, wall0 := cpu(), time.Now()
	tick := time.NewTicker(500 * time.Millisecond)
	last := macos.PasteboardChangeCount()
	polls := 0
	for time.Since(wall0) < 20*time.Second {
		<-tick.C
		n := macos.PasteboardChangeCount()
		if n != last {
			_ = macos.PasteboardTypes()
			_ = macos.FrontAppBundleID()
			last = n
		}
		polls++
	}
	used := cpu() - cpu0
	fmt.Printf("polls=%d cpu=%s wall=%s cpu_pct=%.3f%%\n", polls, used, time.Since(wall0).Round(time.Millisecond),
		100*float64(used)/float64(time.Since(wall0)))
}
