package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"example.com/app/shop"
)

// limit and mode are constants a debugger knows.
const limit = 40

type mode uint8

const (
	idle mode = iota
	busy
)

var (
	total  int
	orders = map[string]*shop.Order{}
	queue  = make(chan shop.Item, 4)
	hooks  []func(string) error
)

type point struct{ x, y float64 }

func (p point) sum() float64 { return p.x + p.y }

func (p *point) move(dx, dy float64) { p.x += dx; p.y += dy }

type shape interface{ sum() float64 }

type pair[K comparable, V any] struct {
	key K
	val V
}

func newPair[K comparable, V any](k K, v V) *pair[K, V] {
	p := pair[K, V]{key: k, val: v}
	return &p
}

func count(n int) func(func(int) bool) {
	return func(yield func(int) bool) {
		for i := 0; i < n; i++ {
			if !yield(i) {
				return
			}
		}
	}
}

func loop(n int) (sum int) {
	for i := range count(n) {
		half := i / 2
		if half > 100 {
			return half
		}
		sum += half
	}
	return sum
}

func classify(v any) (s string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("recovered: %v", r)
		}
	}()
	switch v := v.(type) {
	case shape:
		s = fmt.Sprintf("shape %.1f", v.sum())
	case []string:
		s = strings.Join(v, ",")
	case map[string]int, chan int, [3]int16, *int, func():
		s = "other"
	case error:
		return "", v
	default:
		var buf [64]byte
		n := copy(buf[:], "none")
		s = string(buf[:n])
	}
	return s, nil
}

func counter(step int) func() int {
	n := 0
	return func() int {
		n += step
		total += step
		return n
	}
}

func tiny(m mode) mode { return m }

func state(m mode) string {
	if m == busy {
		return "busy"
	}
	return "idle"
}

func run(args []string) int {
	next := counter(2)
	next()
	p := &point{1, 2}
	p.move(3, 4)
	one := newPair("a", 1)
	two := newPair(shop.Item{Name: "pen"}, []string{"x"})
	orders["first"] = shop.NewOrder(shop.Item{Name: "pen", Cents: 120}, shop.Item{Name: "ink"})
	queue <- shop.Item{}
	hooks = append(hooks, func(s string) error { return errors.New(s) })
	s, err := classify(p)
	fmt.Println(next(), one.val, two.val, orders["first"].Total(), s, err, loop(10), state(tiny(busy)), limit, len(args))
	return 0
}

// dynamic stands for the agent's variable.
var dynamic [4]uint64

func main() {
	dynamic[2] = 1
	os.Exit(run(os.Args))
}
