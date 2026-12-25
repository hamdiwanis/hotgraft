package agent

import (
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/testprog"
)

// TestLeft patches a function while another that calls it twice is between the
// calls. If Request.Left has that one, both calls get to the old version, and
// the patch waits. If it takes too long, the program stays as it is.
func TestLeft(t *testing.T) {
	t.Cleanup(func() { apply(t, request(t, "price")) })
	in, on, res := make(chan bool), make(chan bool), make(chan int, 1)
	stay := func() { res <- testprog.Stay(3, in, on) }
	const why = "price now keeps n"
	left := map[string]string{progPkg + ".Total": "another", progPkg + ".Stay": why}
	req := request(t, "price", "return n * 10", "return n * 100")

	go stay()
	<-in
	resp := Apply(req)
	on <- true
	if got := <-res; !resp.OK || got != 330 {
		t.Fatalf("the call under way returned %d, want 330: %+v", got, resp)
	}
	apply(t, request(t, "price"))

	req.Left = left
	go stay()
	<-in
	t0 := time.Now()
	resp = Apply(req)
	if took := time.Since(t0); resp.OK || !resp.NeedsRestart || resp.Error != why || took < patience {
		t.Errorf("after %v: %+v, want a restart because %s", took, resp, why)
	}
	if got := testprog.Total(3); got != 30 {
		t.Errorf("Total = %d after the failure, want 30", got)
	}
	time.AfterFunc(patience/5, func() { on <- true })
	apply(t, req)
	if got := <-res; got != 60 {
		t.Errorf("the call under way returned %d, want 60", got)
	}
	if got := testprog.Total(3); got != 300 {
		t.Errorf("Total = %d, want 300", got)
	}
}
