//go:build !linux

package osbox

import (
	"fmt"
	"os"
)

// runHold: only Linux holds a workspace's network namespace.
func runHold() int {
	fmt.Fprintln(os.Stderr, "osbox helper: hold is Linux only")
	return 126
}
