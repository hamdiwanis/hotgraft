//go:build !unix

package proto

import (
	"errors"
	"os"
	"syscall"
)

func checkPrivate(dir string) error { return nil }

// ownDir reports whether dir is a directory.
func ownDir(dir string) bool {
	fi, err := os.Stat(dir)
	return err == nil && fi.IsDir()
}

// refused reports whether a connection failed because nobody listens.
func refused(err error) bool {
	const wsaeConnRefused = syscall.Errno(10061)
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, wsaeConnRefused)
}
