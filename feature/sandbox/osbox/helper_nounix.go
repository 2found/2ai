//go:build !unix

package osbox

import (
	"fmt"
	"os"
)

// runHelper: there is no os sandbox on this platform.
func runHelper([]string) int {
	fmt.Fprintln(os.Stderr, "osbox helper: not supported on this platform")
	return 126
}
