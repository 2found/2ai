//go:build unix

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/2found/2ai/core/agentcore"
)

// A named pipe in the workspace parks any thread that opens it for reading, and
// a model with a shell can make one with `mkfifo`. Every call here must return
// an error, not block; a call that has not returned in fifoDeadline fails the
// test instead of hanging the suite.
const fifoDeadline = 3 * time.Second

func within(t *testing.T, name string, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(fifoDeadline):
		t.Fatalf("%s did not return within %s: it is blocked on the pipe", name, fifoDeadline)
		return nil
	}
}

func mustMkfifo(t *testing.T, ws *Workspace, rel string) {
	t.Helper()
	p := filepath.Join(ws.Root(), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
}

func fifoSubstrates(ws *Workspace) map[string]workspaceFS {
	return map[string]workspaceFS{
		"host":    newWorkspaceFS(nil, ws),
		"sandbox": newWorkspaceFS(NewHostSandbox(), ws),
	}
}

func TestWorkspaceFSRefusesFIFO(t *testing.T) {
	ws := mustWorkspace(t)
	mustMkfifo(t, ws, "pipe")
	mustMkfifo(t, ws, "dir/pipe")
	if err := os.Symlink("pipe", filepath.Join(ws.Root(), "link-to-pipe")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, fsys := range fifoSubstrates(ws) {
		for _, rel := range []string{"pipe", "dir/pipe", "link-to-pipe"} {
			if err := within(t, name+" ReadFile "+rel, func() error { _, err := fsys.ReadFile(ctx, rel); return err }); err == nil {
				t.Errorf("%s ReadFile(%s) = nil error", name, rel)
			}
			if err := within(t, name+" ReadRange "+rel, func() error { _, _, err := fsys.ReadRange(ctx, rel, 0, 0); return err }); err == nil {
				t.Errorf("%s ReadRange(%s) = nil error", name, rel)
			}
			if err := within(t, name+" WriteFile "+rel, func() error { return fsys.WriteFile(ctx, rel, []byte("x")) }); err == nil {
				t.Errorf("%s WriteFile(%s) = nil error", name, rel)
			}
			var got []string
			err := within(t, name+" ReadEach "+rel, func() error {
				return fsys.ReadEach(ctx, []string{rel}, 1<<20, func(r string, data []byte) error {
					if data != nil {
						got = append(got, r)
					}
					return nil
				})
			})
			if err != nil || len(got) != 0 {
				t.Errorf("%s ReadEach(%s) = %v, data for %v; want a skip", name, rel, err, got)
			}
		}
	}
}

func TestHostFSNamesTheNonRegularFile(t *testing.T) {
	ws := mustWorkspace(t)
	mustMkfifo(t, ws, "pipe")
	ctx := context.Background()
	for _, fsys := range fifoSubstrates(ws) {
		for _, err := range []error{
			func() error { _, err := fsys.ReadFile(ctx, "pipe"); return err }(),
			func() error { _, _, err := fsys.ReadRange(ctx, "pipe", 0, 0); return err }(),
			fsys.WriteFile(ctx, "pipe", []byte("x")),
		} {
			if err == nil || !strings.Contains(err.Error(), "is not a regular file") {
				t.Errorf("error = %v, want %q", err, "is not a regular file")
			}
		}
	}
	// Refusing the write must leave the pipe and the directory untouched.
	entries, _ := os.ReadDir(ws.Root())
	if len(entries) != 1 || entries[0].Name() != "pipe" {
		t.Errorf("workspace after refused write = %v, want only the pipe", entries)
	}
}

func TestFileToolsOnFIFOReturnErrors(t *testing.T) {
	for name, sb := range map[string]agentcore.Sandbox{"host": nil, "sandbox": NewHostSandbox()} {
		ws := mustWorkspace(t)
		mustMkfifo(t, ws, "pipe")
		hash := strings.Repeat("A", fileHashHexLen)
		ctx := context.Background()
		calls := map[string]func() (string, error){
			"read":       func() (string, error) { return NewReadFileTool(sb, ws).Run(ctx, `{"path":"pipe"}`) },
			"read bytes": func() (string, error) { return NewReadFileTool(sb, ws).Run(ctx, `{"path":"pipe","byte_offset":0}`) },
			"write new":  func() (string, error) { return NewWriteFileTool(sb, ws).Run(ctx, `{"path":"pipe","content":"x"}`) },
			"write hash": func() (string, error) {
				return NewWriteFileTool(sb, ws).Run(ctx, `{"path":"pipe","content":"x","expected_hash":"`+hash+`"}`)
			},
			"edit": func() (string, error) {
				return NewEditFileTool(sb, ws).Run(ctx, `{"path":"pipe","expected_hash":"`+hash+`","old_string":"a","new_string":"b"}`)
			},
			"read-by-lsp": func() (string, error) { _, err := newWorkspaceFS(sb, ws).ReadFile(ctx, "pipe"); return "", err },
		}
		for call, fn := range calls {
			if err := within(t, name+" "+call, func() error { _, err := fn(); return err }); err == nil {
				t.Errorf("%s %s: want an error on a pipe", name, call)
			}
		}
	}
}

func TestSearchToolsSurviveFIFO(t *testing.T) {
	for name, sb := range map[string]agentcore.Sandbox{"host": nil, "sandbox": NewHostSandbox()} {
		ws := mustWorkspace(t)
		mustWrite(t, ws, "a.txt", "needle\n")
		mustMkfifo(t, ws, "pipe.txt")
		mustMkfifo(t, ws, ".gitignore")
		var grep, glob string
		err := within(t, name+" grep+glob", func() error {
			var err error
			if grep, err = NewGrepTool(sb, ws).Run(context.Background(), `{"pattern":"needle"}`); err != nil {
				return err
			}
			glob, err = NewGlobTool(sb, ws).Run(context.Background(), `{"pattern":"*.txt"}`)
			return err
		})
		if err != nil || !strings.Contains(grep, "a.txt") || !strings.Contains(glob, "a.txt") {
			t.Errorf("%s: grep = %q, glob = %q, err = %v", name, grep, glob, err)
		}
	}
}

// The fix must not cost a regular file anything: the open is non-blocking, the
// read is not, and a symlink that stays inside the workspace still resolves.
func TestRegularFilesAndInternalSymlinksStillWork(t *testing.T) {
	big := strings.Repeat("0123456789abcdef\n", 200_000) // 3.4MB, many read calls
	for name, sb := range map[string]agentcore.Sandbox{"host": nil, "sandbox": NewHostSandbox()} {
		ws := mustWorkspace(t)
		mustWrite(t, ws, "real.txt", "hello\nworld\n")
		mustWrite(t, ws, "big.txt", big)
		if err := os.Symlink("real.txt", filepath.Join(ws.Root(), "alias.txt")); err != nil {
			t.Fatal(err)
		}
		fsys := newWorkspaceFS(sb, ws)
		ctx := context.Background()
		for _, rel := range []string{"real.txt", "alias.txt"} {
			data, err := fsys.ReadFile(ctx, rel)
			if err != nil || string(data) != "hello\nworld\n" {
				t.Errorf("%s ReadFile(%s) = %q, %v", name, rel, data, err)
			}
			win, hash, err := fsys.ReadRange(ctx, rel, 6, 5)
			if err != nil || string(win) != "world" || hash != fileContentHash([]byte("hello\nworld\n")) {
				t.Errorf("%s ReadRange(%s) = %q, %q, %v", name, rel, win, hash, err)
			}
		}
		if data, err := fsys.ReadFile(ctx, "big.txt"); err != nil || string(data) != big {
			t.Errorf("%s ReadFile(big) = %d bytes, %v; want %d", name, len(data), err, len(big))
		}
		var seen int
		if err := fsys.ReadEach(ctx, []string{"real.txt", "alias.txt"}, 1<<20, func(_ string, data []byte) error {
			if string(data) == "hello\nworld\n" {
				seen++
			}
			return nil
		}); err != nil || seen != 2 {
			t.Errorf("%s ReadEach saw %d files, %v", name, seen, err)
		}
		// Writing a regular file replaces it atomically and keeps its mode.
		if err := os.Chmod(filepath.Join(ws.Root(), "real.txt"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsys.WriteFile(ctx, "real.txt", []byte("new")); err != nil {
			t.Fatalf("%s WriteFile: %v", name, err)
		}
		if got := mustRead(t, ws, "real.txt"); got != "new" {
			t.Errorf("%s content after write = %q", name, got)
		}
		if info, _ := os.Stat(filepath.Join(ws.Root(), "real.txt")); info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode after write = %v, want 0600", name, info.Mode().Perm())
		}
		if out, err := NewReadFileTool(sb, ws).Run(ctx, `{"path":"alias.txt"}`); err != nil || !strings.Contains(out, "new") {
			t.Errorf("%s read tool via symlink = %q, %v", name, out, err)
		}
	}
}

// A symlink out of the workspace is still refused, pipe or not.
func TestSymlinkEscapeStillRefused(t *testing.T) {
	ws := mustWorkspace(t)
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws.Root(), "out")); err != nil {
		t.Fatal(err)
	}
	if _, err := newWorkspaceFS(nil, ws).ReadFile(context.Background(), "out"); err == nil {
		t.Fatal("read through an escaping symlink succeeded")
	}
}
