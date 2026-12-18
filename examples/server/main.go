// Command server is a small HTTP service for trying hotgraft on realistic
// code: methods, closures, generics, interfaces, a background goroutine, a
// second file and a subpackage. Edit it while `hotgraft run` is serving it;
// the visit counts survive every patch.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	_ "github.com/hamdiwanis/hotgraft/agent"
	"github.com/hamdiwanis/hotgraft/examples/server/store"
)

const greeting = "hello"

// Backend is what the handlers store visits in.
type Backend interface {
	Add(key string) int
	Snapshot() map[string]int
}

// Server holds the state that hot patches must not lose.
type Server struct {
	mu      sync.Mutex
	started time.Time
	ticks   int
	db      Backend
	recent  *Ring[string]
}

func (s *Server) handleHello(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		name = "world"
	}
	n := s.db.Add(store.Normalize(name))
	s.recent.Push(name)
	fmt.Fprintf(w, "%s, %s! (visit %d)\n", greeting, name, n)
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ticks := s.ticks
	s.mu.Unlock()
	visits := s.db.Snapshot()
	resp := struct {
		Uptime string   `json:"uptime"`
		Ticks  int      `json:"ticks"`
		Total  int      `json:"total"`
		Top    []string `json:"top"`
		Recent []string `json:"recent"`
	}{
		Uptime: time.Since(s.started).Round(time.Second).String(),
		Ticks:  ticks,
		Total:  sum(visits),
		Top:    TopN(visits, 3),
		Recent: s.recent.Items(),
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// tick runs once a second from the background loop.
func (s *Server) tick() {
	s.mu.Lock()
	s.ticks++
	s.mu.Unlock()
}

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if *verbose {
			log.Printf("%s %s %v", r.Method, r.URL.Path, time.Since(start))
		}
	})
}

var verbose = flag.Bool("v", false, "log requests")

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "listen address")
	flag.Parse()
	s := &Server{started: time.Now(), db: store.New(), recent: NewRing[string](5)}
	go func() {
		for range time.Tick(time.Second) {
			s.tick()
		}
	}()
	mux := http.NewServeMux()
	mux.HandleFunc("/hello", s.handleHello)
	mux.HandleFunc("/stats", s.handleStats)
	mux.HandleFunc("/health", health)
	log.Printf("listening on http://%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, logging(mux)))
}
