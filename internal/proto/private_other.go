//go:build !unix

package proto

func checkPrivate(dir string) error { return nil }
