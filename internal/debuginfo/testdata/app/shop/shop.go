// Package shop has the types of another package.
package shop

import "sync"

type Item struct {
	Name  string
	Cents int64
}

type Order struct {
	sync.Mutex
	items []Item
	tags  map[string][]Item
}

const Tax = 19

func NewOrder(items ...Item) *Order {
	o := &Order{items: items, tags: map[string][]Item{}}
	for i, it := range items {
		if it.Name == "" {
			continue
		}
		o.tags[it.Name] = items[i:]
	}
	return o
}

func (o *Order) Total() (cents int64) {
	o.Lock()
	defer o.Unlock()
	for _, it := range o.items {
		cents += it.Cents * (100 + Tax) / 100
	}
	return cents
}
