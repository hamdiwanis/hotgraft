//go:build go1.23 && !go1.29
// +build go1.23,!go1.29

package obj

type Name struct {
	Bytes *byte
}

func (n Name) Name() string { return _name(n) }
