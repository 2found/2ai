package osbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestXcodeBundle(t *testing.T) {
	for dir, want := range map[string]string{
		"/Applications/Xcode.app/Contents/Developer":       "/Applications/Xcode.app",
		"/Applications/Xcode-beta.app/Contents/Developer/": "/Applications/Xcode-beta.app",
		"/Applications/Xcode.app":                          "/Applications/Xcode.app",
		"/Library/Developer/CommandLineTools":              "",
		"/Applications/../Users/x/Xcode.app/Contents":      "",
		"/Applications/Tools/Xcode.app/Contents":           "",
		"/Applications/.app":                               "",
		"":                                                 "",
	} {
		if got := xcodeBundle(dir); got != want {
			t.Errorf("%q: got %q, want %q", dir, got, want)
		}
	}
}

// The compilers and git that macOS ships as xcode-select shims run in the
// sandbox when Xcode is the selected developer directory.
func TestDeveloperToolsRun(t *testing.T) {
	requireBackend(t)
	if out, err := exec.Command("xcrun", "--find", "swiftc").Output(); err != nil || len(out) == 0 {
		t.Skip("no developer tools selected")
	}
	f := newFixture(t)
	src := `print("hi from swift")`
	if err := os.WriteFile(filepath.Join(f.ws, "h.swift"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	res := run(t, New(Options{RuntimeDir: testRuntimeDir}), f.shell(`xcrun --find clang && printf 'int main(){return 0;}' > m.c && cc m.c -o m && ./m && swiftc -o h h.swift 2>&1 && ./h`))
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "hi from swift") {
		t.Fatalf("exit %d\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
}

// TestMacOSServicesDenied: a command reaches none of the per-user services
// a macOS session offers: keychain, clipboard, Apple Events, LaunchServices
// (opening apps or URLs), notifications to the user, launchd jobs.
func TestMacOSServicesDenied(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	sb := New(Options{RuntimeDir: testRuntimeDir})
	label := fmt.Sprintf("dev.host.escape.%d", time.Now().UnixNano())
	defer exec.Command("launchctl", "remove", label).Run()
	for name, cmd := range map[string]string{
		"keychain":        "security find-generic-password -a \"$USER\" 2>&1; security dump-keychain login.keychain-db",
		"keychain list":   "security list-keychains -d user && security show-keychain-info login.keychain-db",
		"clipboard read":  "pbpaste >/dev/null",
		"clipboard write": "echo osbox-escape | pbcopy",
		"apple events":    `osascript -e 'tell application "System Events" to get name of every process'`,
		"open app":        "open -g -a TextEdit",
		"open url":        "open -g https://example.com",
		"launchd job":     "launchctl submit -l " + label + " -- /usr/bin/true",
		"screen capture":  "screencapture -x shot.png && test -s shot.png",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath(strings.Fields(cmd)[0]); err != nil {
				t.Skipf("%s not installed", strings.Fields(cmd)[0])
			}
			res := run(t, sb, f.shell("echo sandbox-ran; "+cmd))
			if !strings.Contains(res.Stdout, "sandbox-ran") {
				t.Fatalf("the sandbox did not start the command: exit %d\nstderr=%s", res.ExitCode, res.Stderr)
			}
			if res.ExitCode == 0 {
				t.Fatalf("%q succeeded inside the sandbox:\nstdout=%s\nstderr=%s", cmd, res.Stdout, res.Stderr)
			}
		})
	}
	if out, _ := exec.Command("launchctl", "list", label).CombinedOutput(); !strings.Contains(string(out), "Could not find") && len(out) > 0 && !strings.Contains(string(out), "No such") {
		t.Fatalf("a launchd job was registered from the sandbox: %s", out)
	}
	if _, err := os.Stat(filepath.Join(f.ws, "shot.png")); err == nil {
		if info, _ := os.Stat(filepath.Join(f.ws, "shot.png")); info.Size() > 0 {
			t.Fatal("the sandbox captured the screen")
		}
	}
}
