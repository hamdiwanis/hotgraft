// Command counter is the spike's test program: a loop with in-memory state
// that calls Render on every tick. Week 1 redirects Render to RenderV2, which
// is already compiled into the binary, and checks that state survives.
//
// Build it in dev mode:
//
//	go build -gcflags=all=-l -o bin/counter ./examples/counter
//
// Then send SIGUSR1 to patch Render -> RenderV2 and SIGUSR2 to undo it, or run
// with -auto N to patch after N ticks and exit after 2N.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

type Event struct {
	Tick int
	At   time.Time
}

type State struct {
	Ticks  int
	Seen   map[string]int
	Events []Event
}

//go:noinline
func Render(s *State) string {
	return fmt.Sprintf("v1 tick=%d events=%d", s.Ticks, len(s.Events))
}

//go:noinline
func RenderV2(s *State) string {
	return fmt.Sprintf("v2 >>> tick=%d events=%d seen=%v <<<", s.Ticks, len(s.Events), s.Seen)
}

// Label is deliberately small and has no //go:noinline. Without
// -gcflags=all=-l the compiler inlines it into its callers, and patching its
// symbol then has no effect at those call sites.
func Label() string { return "label-v1" }

func LabelV2() string { return "label-v2" }

func main() {
	interval := flag.Duration("interval", 100*time.Millisecond, "tick interval")
	auto := flag.Int("auto", 0, "patch after N ticks, undo after 2N, exit after 3N (0 = wait for signals)")
	workers := flag.Int("workers", 0, "goroutines calling Render in a tight loop")
	gc := flag.Bool("gc", false, "run runtime.GC in a loop")
	target := flag.String("target", "render", "function to patch: render or label")
	quiet := flag.Bool("quiet", false, "print only state changes and the summary")
	flip := flag.Int("flip", 0, "toggle the patch on every tick, N times, then exit")
	flag.Parse()

	s := &State{Seen: map[string]int{}}

	// Workers hammer the function while it is being patched.
	var calls [2]atomic.Int64 // [0] = v1 results, [1] = v2 results
	var wg sync.WaitGroup
	stop := make(chan struct{})
	shared := &State{Ticks: 42, Seen: map[string]int{}}
	for i := 0; i < *workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				var out string
				if *target == "label" {
					out = Label()
				} else {
					out = Render(shared)
				}
				if strings.Contains(out, "v2") {
					calls[1].Add(1)
				} else {
					calls[0].Add(1)
				}
			}
		}()
	}
	if *gc {
		go func() {
			for {
				select {
				case <-stop:
					return
				default:
					runtime.GC()
					time.Sleep(time.Millisecond)
				}
			}
		}()
	}

	var patch *trampoline.Patch
	doPatch := func() {
		if patch != nil {
			return
		}
		from, to := any(Render), any(RenderV2)
		if *target == "label" {
			from, to = Label, LabelV2
		}
		t0 := time.Now()
		p, err := trampoline.Redirect(from, to)
		if err != nil {
			fmt.Fprintln(os.Stderr, "patch failed:", err)
			os.Exit(1)
		}
		patch = p
		if !*quiet {
			fmt.Printf("== patched %s in %v (%s)\n", *target, time.Since(t0), p.Info())
		}
	}
	undo := func() {
		if patch == nil {
			return
		}
		if err := patch.Undo(); err != nil {
			fmt.Fprintln(os.Stderr, "undo failed:", err)
			os.Exit(1)
		}
		patch = nil
		if !*quiet {
			fmt.Println("== undone")
		}
	}

	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGUSR1, syscall.SIGUSR2, os.Interrupt, syscall.SIGTERM)

	fmt.Printf("counter pid=%d target=%s workers=%d gc=%v\n", os.Getpid(), *target, *workers, *gc)
	tick := time.NewTicker(*interval)
	defer tick.Stop()
	last := ""
	for {
		select {
		case sig := <-sigs:
			switch sig {
			case syscall.SIGUSR1:
				doPatch()
			case syscall.SIGUSR2:
				undo()
			default:
				close(stop)
				wg.Wait()
				summary(s, &calls)
				return
			}
		case now := <-tick.C:
			s.Ticks++
			s.Events = append(s.Events, Event{Tick: s.Ticks, At: now})
			var out string
			if *target == "label" {
				out = Label()
			} else {
				out = Render(s)
			}
			key := strings.Fields(out)[0]
			s.Seen[key]++
			if !*quiet || key != last {
				fmt.Println(out)
			}
			last = key
			if *flip > 0 {
				if patch == nil {
					doPatch()
				} else {
					undo()
				}
				if *flip--; *flip == 0 {
					close(stop)
					wg.Wait()
					summary(s, &calls)
					return
				}
			}
			if *auto > 0 {
				switch s.Ticks {
				case *auto:
					doPatch()
				case 2 * *auto:
					undo()
				case 3 * *auto:
					close(stop)
					wg.Wait()
					summary(s, &calls)
					return
				}
			}
		}
	}
}

func summary(s *State, calls *[2]atomic.Int64) {
	fmt.Printf("== done ticks=%d events=%d seen=%v worker-calls v1=%d v2=%d\n",
		s.Ticks, len(s.Events), s.Seen, calls[0].Load(), calls[1].Load())
}
