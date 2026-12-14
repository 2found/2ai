//go:build unix

package osbox

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

// runHelper is the helper's main: it fails with 126 when it cannot keep a
// limit, so a command never runs unbounded.
func runHelper(args []string) int {
	spec, err := parseHelper(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "osbox helper:", err)
		return 126
	}
	if err := applyLimits(spec.limits, spec.userProc); err != nil {
		fmt.Fprintln(os.Stderr, "osbox helper: resource limits:", err)
		return 126
	}
	if spec.socket == "" {
		path, err := exec.LookPath(spec.argv[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, "osbox:", err)
			return 127
		}
		err = syscall.Exec(path, spec.argv, os.Environ())
		fmt.Fprintln(os.Stderr, "osbox:", err)
		return 126
	}
	return runBridged(spec)
}

// runBridged serves the loopback bridge and runs the command as its child,
// passing the command's exit status through.
func runBridged(spec helperSpec) int {
	ln, err := net.Listen("tcp", spec.listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "osbox helper: bridge:", err)
		return 126
	}
	go bridge(ln, spec.socket)
	cmd := exec.Command(spec.argv[0], spec.argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = bridgeEnv(os.Environ(), spec.listen, ln.Addr().String())
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "osbox:", err)
		return 127
	}
	go func() {
		for sig := range signals {
			_ = cmd.Process.Signal(sig)
		}
	}()
	err = cmd.Wait()
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	return 126
}

// bridge forwards each loopback connection to the proxy socket, byte for
// byte: the proxy outside does all the checking.
func bridge(ln net.Listener, socket string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			up, err := net.Dial("unix", socket)
			if err != nil {
				return
			}
			defer up.Close()
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(up, c); done <- struct{}{} }()
			go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
			<-done
		}()
	}
}
