//go:build unix

package osbox

import "syscall"

// openNonblock makes opening a FIFO or device return at once.
const openNonblock = syscall.O_NONBLOCK
