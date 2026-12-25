# Packages that use cgo: patch the Go code without a restart

Any change in a package that uses cgo restarts the program. Low priority: a lot of work for few users.

- [ ] Find out what it would take to patch only the Go functions of such a package, if its C code did not change
