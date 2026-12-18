// Package store counts visits in memory.
package store

import (
	"strings"
	"sync"
)

type Store struct {
	mu     sync.Mutex
	counts map[string]int
}

func New() *Store { return &Store{counts: map[string]int{}} }

// Add counts one visit for key and returns its total.
func (s *Store) Add(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts[key]++
	return s.counts[key]
}

func (s *Store) Snapshot() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := make(map[string]int, len(s.counts))
	for k, v := range s.counts {
		m[k] = v
	}
	return m
}

// Normalize turns a name into a store key.
func Normalize(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
