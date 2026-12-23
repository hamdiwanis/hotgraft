//go:build unix

package proto

import (
	"errors"
	"os"
	"syscall"
)

// checkPrivate reports an error unless dir is a real directory owned by the
// current user with no access for group or others.
func checkPrivate(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.New("not a directory")
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return errors.New("not owned by the current user")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return errors.New("open to other users (want mode 0700)")
	}
	return nil
}

// ownDir reports whether dir is a directory of the current user.
func ownDir(dir string) bool {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// refused reports whether a connection failed because nobody listens.
func refused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
