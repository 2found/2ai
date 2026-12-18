//go:build !unix

package osbox

// openNonblock is zero where open(2) has no pipe semantics to avoid.
const openNonblock = 0
