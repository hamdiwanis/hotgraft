// Command life is the hotgraft demo: a coloured Game of Life in the terminal.
//
//	hotgraft run ./examples/life
//
// While it runs, edit Rule, Glyph or Title below and save. The new code is
// live within a frame, and the board, cell ages and generation count carry on
// where they were. A restart would wipe them.
package main

import (
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "github.com/hamdiwanis/hotgraft/agent"
)

// Rule decides whether a cell lives in the next generation, given whether it
// is alive now and how many of its 8 neighbours are alive.
// Try HighLife: born on 3 or 6 neighbours.
func Rule(alive bool, n int) bool {
	if alive {
		return n == 2 || n == 3
	}
	return n == 3
}

// Glyph draws a live cell that has survived age generations.
// Try other colours (ANSI 256-colour codes) or characters.
func Glyph(age int) string {
	colors := []int{51, 45, 39, 33, 27, 21, 57, 93}
	c := colors[min(age, len(colors)-1)]
	return fmt.Sprintf("\x1b[38;5;%dm█", c)
}

// Title is shown above the board.
func Title(gen, alive int) string {
	return fmt.Sprintf("hotgraft life · generation %d · %d alive", gen, alive)
}

// World is the state that survives every edit.
type World struct {
	W, H  int
	Age   []int // -1 = dead, otherwise generations survived
	next  []int
	Gen   int
	Alive int
}

func NewWorld(w, h int, density float64, seed int64) *World {
	r := rand.New(rand.NewSource(seed))
	wd := &World{W: w, H: h, Age: make([]int, w*h), next: make([]int, w*h)}
	for i := range wd.Age {
		wd.Age[i] = -1
		if r.Float64() < density {
			wd.Age[i] = 0
		}
	}
	return wd
}

// Step advances one generation using Rule.
func (wd *World) Step() {
	wd.Alive = 0
	for y := 0; y < wd.H; y++ {
		for x := 0; x < wd.W; x++ {
			n := 0
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					if (dx != 0 || dy != 0) && wd.Age[wd.idx(x+dx, y+dy)] >= 0 {
						n++
					}
				}
			}
			i := wd.idx(x, y)
			alive := wd.Age[i] >= 0
			switch {
			case Rule(alive, n) && alive:
				wd.next[i] = wd.Age[i] + 1
			case Rule(alive, n):
				wd.next[i] = 0
			default:
				wd.next[i] = -1
			}
			if wd.next[i] >= 0 {
				wd.Alive++
			}
		}
	}
	wd.Age, wd.next = wd.next, wd.Age
	wd.Gen++
}

func (wd *World) idx(x, y int) int {
	x = (x + wd.W) % wd.W
	y = (y + wd.H) % wd.H
	return y*wd.W + x
}

// Frame renders the board with Glyph and Title.
func (wd *World) Frame() string {
	var b strings.Builder
	b.WriteString("\x1b[H\x1b[0m")
	b.WriteString(Title(wd.Gen, wd.Alive))
	b.WriteString("\x1b[K\n")
	for y := 0; y < wd.H; y++ {
		for x := 0; x < wd.W; x++ {
			if a := wd.Age[y*wd.W+x]; a >= 0 {
				b.WriteString(Glyph(a))
			} else {
				b.WriteString(" ")
			}
		}
		b.WriteString("\x1b[0m\n")
	}
	return b.String()
}

func main() {
	w := flag.Int("w", 80, "board width")
	h := flag.Int("h", 32, "board height")
	fps := flag.Int("fps", 12, "frames per second")
	seed := flag.Int64("seed", 1, "random seed")
	flag.Parse()

	wd := NewWorld(*w, *h, 0.3, *seed)
	fmt.Print("\x1b[?1049h\x1b[?25l\x1b[2J") // alternate screen, hide cursor
	restore := func() { fmt.Print("\x1b[0m\x1b[?25h\x1b[?1049l") }
	defer restore()

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	tick := time.NewTicker(time.Second / time.Duration(*fps))
	defer tick.Stop()
	for {
		select {
		case <-sigs:
			return
		case <-tick.C:
			os.Stdout.WriteString(wd.Frame())
			wd.Step()
		}
	}
}
