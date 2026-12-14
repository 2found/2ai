//go:build !linux

package osbox

// netHolder holds a workspace's network namespace on Linux only.
type netHolder struct{}

func sharesNetwork() bool { return false }
