package trampoline

import (
	"bytes"
	"errors"
	"testing"
)

// A function whose new version is out of the reach of a branch stays as it is.
func TestRedirectTooFar(t *testing.T) {
	from := funcAddr(target)
	was := bytes.Clone(code(from, 32))
	for _, off := range []uintptr{1 << 27, 1 << 40, ^uintptr(1<<27 + 3)} {
		if _, err := RedirectAddr(from, from+off); !errors.Is(err, ErrTooFar) {
			t.Errorf("%#x bytes away: got %v, want ErrTooFar", off, err)
		}
	}
	if now := code(from, 32); !bytes.Equal(now, was) {
		t.Errorf("the code changed from % x to % x", was, now)
	}
	for _, off := range []uintptr{1<<27 - 4, 1<<64 - 1<<27} {
		if n := len(jumpTo(from, from+off)); n != 4 {
			t.Errorf("%#x bytes away: a jump of %d bytes, want 4", off, n)
		}
	}
}
