//go:build !unix

package sandbox

// openNonblock is zero where there is no POSIX open(2) to block: a platform
// without named pipes in the file namespace has nothing to refuse early.
const openNonblock = 0
