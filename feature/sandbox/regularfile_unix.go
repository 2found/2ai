//go:build unix

package sandbox

import "syscall"

// openNonblock makes opening a FIFO or device for reading return at once
// instead of waiting for the other end.
const openNonblock = syscall.O_NONBLOCK
