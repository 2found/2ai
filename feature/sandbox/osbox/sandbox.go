// Package osbox is the "os" execution sandbox: every command a tool runs
// goes under the operating system's own sandbox (Seatbelt through
// sandbox-exec on macOS, bubblewrap on Linux) instead of running as the
// host's user. It implements agentcore.ProcessSandbox and
// agentcore.HostPathSandbox, so the sandbox package's tools run in it
// unchanged.
//
// What a command gets: read access to system and toolchain directories, the
// agent's workspace and a private temporary directory (plus
// Options.ReadAllow); write access to the workspace minus the host's own
// directory in it (Options.RuntimeDir) and the git files a host tool would
// execute, and to its temporary directory; no environment from the host; no
// network except, when the call's allowlist names hosts, HTTP(S) through a
// host-side egress proxy that admits only those hosts; resource limits (CPU,
// file size, processes, memory on Linux) and a wall-clock deadline that kills
// the whole process tree. When the backend cannot run, the call fails with
// what to fix: nothing ever falls back to the host.
//
// The host binary must call MaybeRunHelper first thing in main: the sandbox
// re-executes it as the helper that applies the limits.
package osbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/2found/2ai/core/agentcore"
)

// Limits are the resource caps of one call.
type Limits struct {
	CPUSeconds int   // per process
	FileBytes  int64 // largest file a process may write
	Procs      int   // processes (macOS: on top of the user's current count)
	MemoryMB   int   // data segment per process (Linux only)
}

// DefaultLimits apply where the request names none.
var DefaultLimits = Limits{CPUSeconds: 3600, FileBytes: 1 << 30, Procs: 256, MemoryMB: 4096}

// defaultTimeoutS bounds a command that named no timeout, as the host
// substrate does.
const defaultTimeoutS = 30.0

// Options configure a Sandbox.
type Options struct {
	// ReadAllow are extra host paths the command may read; "~/" is the host
	// user's home.
	ReadAllow []string
	// WriteAllow are host folders the command may also change, each mounted
	// writable at its own real path; "~/" is the host user's home. The
	// RuntimeDir and git files inside one stay read-only, as in a workspace
	// (grantProtected). Never "/", the home or a folder holding it, whatever
	// the caller passes.
	WriteAllow []string
	// RuntimeDir is the directory the host keeps for itself in every
	// workspace (a name such as ".runtime"), "" for none. It is created in
	// each writable mount before the command runs, so the command can never
	// create or own it, and it stays read-only there and in every WriteAllow
	// folder.
	RuntimeDir string
	// PortsEnv names the variable that lists the loopback ports reserved for
	// a workspace (LocalServers); "" is DefaultPortsEnv.
	PortsEnv string
	// GitName and GitEmail are the identity in the global git config a
	// command gets when its HOME keeps none; "" is DefaultGitName and
	// DefaultGitEmail.
	GitName, GitEmail string
	// AllowHint follows every egress refusal, in the proxy's 403 body and in
	// the note appended to the command's stderr: how a person can allow the
	// host, and what to do until then. "" adds nothing.
	AllowHint string
	// OnDenied is called once per host the egress proxy refused in a call.
	OnDenied func(host string)
	// DataDir is the host's data dir. Every call's token is tagged with it
	// (OwnerTag) and, on macOS, its process group is recorded under it while
	// it runs, so the next host process on it ends what this one left
	// (ReapOrphans).
	DataDir string
	// Limits replaces DefaultLimits field by field where non-zero.
	Limits Limits
	// AskOffline gives a call without network an egress proxy that refuses
	// every host, so OnDenied learns which host the command wanted and a
	// person can allow it. The command is as offline as without it.
	AskOffline bool
	// LocalServers lets a command's servers listen on loopback ports
	// reserved for its workspace (named in PortsEnv) and its clients reach
	// them, on macOS. On Linux a command always has a loopback of its own.
	LocalServers bool
	// Home names a separate home directory for a workspace (by its host
	// path), or "" to keep HOME at the workspace. A code worktree uses it:
	// tools drop caches in HOME (npm, pip, git), and a repository must not
	// collect them. The directory is created, writable, and bound at its own
	// path; it is not under the workspace, so nothing in it is ever staged.
	// Toolchain lookup caches in TMPDIR (xcrun_db) are then kept in its .tmp
	// folder between calls (keepTmp); TMPDIR stays private to each call.
	Home func(workspace string) string
	// Cache names a build and package cache folder for a workspace (by its
	// host path), or "" for none. Unlike Home it may be shared by several
	// workspaces (the worktrees of one repository), so a build in one starts
	// warm in the next: GOCACHE, GOMODCACHE, the npm cache, the pnpm store,
	// bun's install cache and pip's cache point into it (cacheEnv). The
	// directory is created, writable, and bound at its own path; like a
	// WriteAllow folder it is never "/" or the user's home. A host shares one
	// only between workspaces that may already change each other's builds.
	Cache func(workspace string) string
}

// Sandbox is the os backend. The zero value is not usable; use New.
type Sandbox struct {
	opts Options

	mu sync.Mutex
	// ports are the loopback ports reserved per workspace (host path), kept
	// for the Sandbox's life so a server started in one call is reachable
	// from the next.
	ports map[string][]int
	// holders keep each workspace's network namespace (Linux).
	holders map[string]*netHolder
}

// Defaults for the Options a host leaves empty.
const (
	DefaultPortsEnv = "SANDBOX_PORTS"
	DefaultGitName  = "Sandbox"
	DefaultGitEmail = "sandbox@localhost"
)

// New returns the os backend for opts.
func New(opts Options) *Sandbox {
	if opts.PortsEnv == "" {
		opts.PortsEnv = DefaultPortsEnv
	}
	if opts.GitName == "" {
		opts.GitName = DefaultGitName
	}
	if opts.GitEmail == "" {
		opts.GitEmail = DefaultGitEmail
	}
	// One line each: a newline would write its own git config.
	oneLine := strings.NewReplacer("\n", " ", "\r", " ")
	opts.GitName, opts.GitEmail = oneLine.Replace(opts.GitName), oneLine.Replace(opts.GitEmail)
	opts.RuntimeDir = filepath.Clean(strings.TrimSpace(opts.RuntimeDir))
	if opts.RuntimeDir == "." || filepath.IsAbs(opts.RuntimeDir) || strings.Contains(opts.RuntimeDir, "..") {
		opts.RuntimeDir = ""
	}
	return &Sandbox{opts: opts}
}

// Protected are the workspace-relative paths a sandboxed command may not
// write under o: the RuntimeDir, when there is one, and the git files a host
// tool would execute.
func (o Options) Protected() []string {
	out := []string{".git/hooks", ".git/config"}
	if dir := strings.TrimSpace(o.RuntimeDir); dir != "" {
		out = append([]string{dir}, out...)
	}
	return out
}

var (
	_ agentcore.ProcessSandbox  = (*Sandbox)(nil)
	_ agentcore.HostPathSandbox = (*Sandbox)(nil)
)

// ErrUnavailable wraps every reason the backend cannot run on this machine.
var ErrUnavailable = errors.New("the os sandbox is unavailable")

// launch is one prepared call: the command line that starts it under the
// sandbox, and what to release afterwards.
type launch struct {
	argv    []string
	env     []string
	dir     string
	proxy   *proxy
	cleanup []func()
	// token marks every process of the call (callEnv), and started is when the
	// call began: together they find what left the process group (reapCall).
	token   string
	started time.Time
	// calls is where the call's process group is recorded while it runs
	// (track), "" for none.
	calls string
}

// callEnv names the environment variable holding a call's token.
const callEnv = "OSBOX_CALL"

// reap kills what the call left running outside its process group.
func (l *launch) reap() { reapCall(l.token, l.started) }

func (l *launch) release() {
	l.reap()
	l.proxy.stop()
	for i := len(l.cleanup) - 1; i >= 0; i-- {
		l.cleanup[i]()
	}
}

// Exec runs one command to completion. A non-zero exit, a kill by a limit or
// the deadline are results; an error means the sandbox itself could not run
// the command, and then nothing ran.
func (s *Sandbox) Exec(ctx context.Context, req agentcore.SandboxExec) (agentcore.SandboxResult, error) {
	l, err := s.prepare(req)
	if err != nil {
		return agentcore.SandboxResult{}, err
	}
	defer l.release()
	runCtx, cancel := runContext(ctx, req.Constraints.TimeoutSeconds)
	defer cancel()
	cmd := l.command(runCtx)
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	stdout, stderr, runErr := runToExit(cmd, l)
	res := agentcore.SandboxResult{Stdout: stdout, Stderr: stderr + l.proxy.note()}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		res.Killed, res.KillReason = true, deadlineReason
		return res, nil
	}
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			res.ExitCode = ee.ExitCode()
			if res.ExitCode < 0 {
				res.ExitCode = 128 + signalOf(ee)
			}
			return res, nil
		}
		return res, fmt.Errorf("os sandbox: %w", runErr)
	}
	return res, nil
}

// maxOutput caps what Exec keeps of each stream; the rest is discarded
// (the tools truncate far below this before the model sees it).
const maxOutput = 8 << 20

// capped keeps the first maxOutput bytes written to it.
type capped struct{ bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if room := maxOutput - c.Len(); room > 0 {
		c.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// runToExit runs cmd and returns its output once it has exited. The call
// ends with the command: whatever it left running in the background (a
// "cmd &", a daemon) is killed then, rather than holding the output open
// until the deadline.
func runToExit(cmd *exec.Cmd, l *launch) (string, string, error) {
	outR, outW, err := os.Pipe()
	if err != nil {
		return "", "", err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return "", "", err
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	var stdout, stderr capped
	var wg sync.WaitGroup
	drain := func(dst *capped, r *os.File) {
		defer wg.Done()
		_, _ = io.Copy(dst, r)
	}
	err = cmd.Start()
	if err == nil {
		l.track(cmd.Process.Pid)
	}
	_ = outW.Close()
	_ = errW.Close()
	if err != nil {
		_ = outR.Close()
		_ = errR.Close()
		return "", "", err
	}
	wg.Add(2)
	go drain(&stdout, outR)
	go drain(&stderr, errR)
	runErr := cmd.Wait()
	_ = killProcessGroup(cmd)
	l.reap()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		// A process that left the group and was not found (it scrubbed its
		// environment) still holds the pipe: stop reading it.
		_ = outR.Close()
		_ = errR.Close()
		<-done
	}
	_ = outR.Close()
	_ = errR.Close()
	return stdout.String(), stderr.String(), runErr
}

// Start launches an interactive command under the same rules as Exec; its
// deadline covers the whole process lifetime.
func (s *Sandbox) Start(ctx context.Context, req agentcore.SandboxExec) (agentcore.SandboxProcess, error) {
	if req.Stdin != "" {
		return nil, fmt.Errorf("os sandbox: an interactive process cannot use preloaded stdin")
	}
	l, err := s.prepare(req)
	if err != nil {
		return nil, err
	}
	runCtx, cancel := runContext(ctx, req.Constraints.TimeoutSeconds)
	cmd := l.command(runCtx)
	p, err := startProcess(cmd, runCtx, cancel, l)
	if err != nil {
		l.release()
		return nil, err
	}
	return p, nil
}

const deadlineReason = "execution deadline exceeded"

func runContext(ctx context.Context, seconds float64) (context.Context, context.CancelFunc) {
	if seconds < 0 {
		return context.WithCancel(ctx)
	}
	if seconds == 0 {
		seconds = defaultTimeoutS
	}
	return context.WithTimeout(ctx, time.Duration(seconds*float64(time.Second)))
}

// command is the child that starts the call: in its own process group,
// killed as a group when ctx ends, with only the sandbox's environment.
func (l *launch) command(ctx context.Context) *exec.Cmd {
	cmd := exec.CommandContext(ctx, l.argv[0], l.argv[1:]...)
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = l.dir
	cmd.Env = l.env
	return cmd
}

// limits merges the request's caps over the sandbox's and the defaults.
func (s *Sandbox) limits(c agentcore.SandboxLimits) Limits {
	l := DefaultLimits
	o := s.opts.Limits
	if o.CPUSeconds > 0 {
		l.CPUSeconds = o.CPUSeconds
	}
	if o.FileBytes > 0 {
		l.FileBytes = o.FileBytes
	}
	if o.Procs > 0 {
		l.Procs = o.Procs
	}
	if o.MemoryMB > 0 {
		l.MemoryMB = o.MemoryMB
	}
	if c.PidsLimit > 0 {
		l.Procs = c.PidsLimit
	}
	if c.MemoryMB > 0 {
		l.MemoryMB = c.MemoryMB
	}
	// The CPU cap backs up the wall-clock deadline for a process that left
	// the group; it never cuts a command short of its own deadline.
	if c.TimeoutSeconds > 0 {
		l.CPUSeconds = max(l.CPUSeconds, int(math.Ceil(c.TimeoutSeconds))+30)
	}
	return l
}

// prepare checks the backend, resolves the mounts and builds the command
// line. Nothing has run when it fails.
func (s *Sandbox) prepare(req agentcore.SandboxExec) (*launch, error) {
	if len(req.Argv) == 0 {
		return nil, fmt.Errorf("os sandbox: empty argv")
	}
	if err := Available(); err != nil {
		return nil, err
	}
	helper, err := helperPath()
	if err != nil {
		return nil, err
	}
	l := &launch{token: s.callToken(), started: time.Now().Add(-time.Second), calls: callsDir(s.opts.DataDir)}
	ok := false
	defer func() {
		if !ok {
			l.release()
		}
	}()
	tmp, err := os.MkdirTemp("", "osbox-")
	if err != nil {
		return nil, fmt.Errorf("os sandbox: private tmp: %w", err)
	}
	l.cleanup = append(l.cleanup, func() { _ = os.RemoveAll(tmp) })
	p := Policy{Tmp: realPath(tmp)}
	for _, m := range req.Mounts {
		src := strings.TrimSpace(m.Source)
		if src == "" || !filepath.IsAbs(src) || strings.TrimSpace(m.Target) == "" {
			return nil, fmt.Errorf("os sandbox: a mount needs an absolute source and a target")
		}
		info, err := os.Stat(src)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("os sandbox: mount source %s is not a directory", src)
		}
		real := realPath(src)
		p.Mounts = append(p.Mounts, Mount{Source: real, Target: filepath.Clean(m.Target), ReadOnly: m.ReadOnly})
		if !m.ReadOnly {
			// The runtime dir belongs to the host; it exists before the
			// command does, so the command can never create (and own) it.
			if dir := s.opts.RuntimeDir; dir != "" {
				if err := os.MkdirAll(filepath.Join(real, dir), 0o700); err != nil {
					return nil, fmt.Errorf("os sandbox: %w", err)
				}
			}
			p.Protected = append(p.Protected, protectedPaths(real, s.opts.RuntimeDir)...)
			// A worktree's .git file points into its repository: let git read
			// it (status, log, diff) without being able to write any of it.
			for _, r := range gitReadRoots(real) {
				if !slices.Contains(p.Read, r) {
					p.Read = append(p.Read, r)
				}
			}
		}
	}
	for _, r := range s.opts.ReadAllow {
		r = expandHome(strings.TrimSpace(r))
		if filepath.IsAbs(r) {
			p.Read = append(p.Read, realPath(r))
		}
	}
	for _, w := range s.opts.WriteAllow {
		if real, ok := writableFolder(w); ok && !slices.ContainsFunc(p.Mounts, func(m Mount) bool { return m.Source == real }) {
			p.Mounts = append(p.Mounts, Mount{Source: real, Target: real})
			p.Protected = append(p.Protected, grantProtected(real, s.opts.RuntimeDir)...)
		}
	}
	allow := NewAllowlist(req.Constraints.NetworkAllow)
	if req.Constraints.Network && allow.Empty() {
		return nil, fmt.Errorf("os sandbox: network was requested with an empty allowlist; name the hosts, or \"*\"")
	}
	network := req.Constraints.Network && !allow.Empty()
	if !req.Constraints.Network && s.opts.AskOffline && s.opts.OnDenied != nil {
		// allow is empty: the proxy refuses every host and reports it.
		allow, network = Allowlist{}, true
	}
	workdir, hostWorkdir := sandboxWorkdir(req.Workdir, p.Mounts, p.Tmp)
	if runtime.GOOS != "linux" {
		// Seatbelt cannot move a path: the command sees real host paths.
		workdir = hostWorkdir
	}
	// What a workspace holds (its network namespace, server ports, home) is
	// keyed by the workspace, the writable mount the command starts in, never
	// by the directory the caller named inside it: a model choosing a new
	// subdirectory each call must not make a new holder or reservation.
	workspace := workspaceOf(hostWorkdir, p.Mounts)
	// A process given the workspace read-only (a language server) keeps the
	// workspace's home all the same: its tools need a writable HOME for their
	// caches (go list fails without a build cache), and sharing bash's
	// keeps them warm.
	homeKey := workspace
	if homeKey == "" {
		homeKey = mountOf(hostWorkdir, p.Mounts)
	}
	home, homeInside := hostWorkdir, workdir
	if s.opts.Home != nil && homeKey != "" {
		if h := s.opts.Home(homeKey); h != "" {
			if err := os.MkdirAll(h, 0o700); err != nil {
				return nil, fmt.Errorf("os sandbox: home: %w", err)
			}
			h = realPath(h)
			p.Mounts = append(p.Mounts, Mount{Source: h, Target: h})
			home, homeInside = h, h
		}
	}
	separateHome := home != hostWorkdir
	if home == hostWorkdir && workspace == "" && homeKey != "" {
		// Read-only and no home of its own: the private tmp, which it can write.
		home, homeInside = p.Tmp, tmpInside(p.Tmp)
	}
	cache, err := s.cacheDir(homeKey, &p)
	if err != nil {
		return nil, err
	}
	env := sandboxEnv(req.Env, p, workdir)
	env[callEnv] = l.token
	cacheEnv(env, cache)
	if home != hostWorkdir {
		env["HOME"] = homeInside
		homeCaches(env, homeInside)
	}
	if separateHome {
		l.cleanup = append(l.cleanup, keepTmp(home, p.Tmp))
	}
	gitIdentity(env, p.Tmp, home, s.opts.GitName, s.opts.GitEmail)
	if ports := s.serverPorts(workspace); len(ports) > 0 {
		p.ServerPorts = ports
		// An allowlisted loopback service is the host's, reached through the
		// proxy; then loopback cannot also go direct to the command's servers.
		serverEnv(env, s.opts.PortsEnv, ports, !allow.NamesLoopback())
	}
	spec := helperSpec{limits: s.limits(req.Constraints), argv: req.Argv}
	if err := s.platform(l, &p, &spec, env, workdir, hostWorkdir, workspace, helper, network, allow); err != nil {
		return nil, err
	}
	ok = true
	return l, nil
}

// sandboxWorkdir is where the command starts, inside the sandbox and on the
// host: the mount whose target is the requested workdir, else the private
// tmp (a command that names no workspace never starts in the runtime's).
func sandboxWorkdir(want string, mounts []Mount, tmp string) (inside, host string) {
	want = strings.TrimSpace(want)
	for _, m := range mounts {
		if want != "" && filepath.Clean(want) == m.Target {
			return m.Target, m.Source
		}
	}
	for _, m := range mounts {
		if want != "" && within(filepath.Clean(want), m.Target) {
			rel, _ := filepath.Rel(m.Target, filepath.Clean(want))
			return want, filepath.Join(m.Source, rel)
		}
	}
	return tmpInside(tmp), tmp
}

// workspaceOf is the source of the writable mount that holds hostWorkdir,
// "" when the command starts in its private tmp.
func workspaceOf(hostWorkdir string, mounts []Mount) string {
	for _, m := range mounts {
		if !m.ReadOnly && (hostWorkdir == m.Source || within(hostWorkdir, m.Source)) {
			return m.Source
		}
	}
	return ""
}

// mountOf is the source of any mount, read-only included, that holds
// hostWorkdir; "" when the command starts in its private tmp.
func mountOf(hostWorkdir string, mounts []Mount) string {
	for _, m := range mounts {
		if hostWorkdir == m.Source || within(hostWorkdir, m.Source) {
			return m.Source
		}
	}
	return ""
}

// tmpInside is the private tmp as the command sees it.
func tmpInside(tmp string) string {
	if runtime.GOOS == "linux" {
		return "/tmp"
	}
	return tmp
}

// sandboxEnv is the command's whole environment: the caller's, then a PATH
// of readable directories, the locale, HOME at the workdir and TMPDIR at the
// private tmp. The runtime's own environment never reaches it.
func sandboxEnv(req map[string]string, p Policy, workdir string) map[string]string {
	env := map[string]string{}
	for k, v := range req {
		env[k] = v
	}
	if env["PATH"] == "" {
		readable := append(append(slices.Clone(systemRoots()), p.Read...), p.Tmp)
		for _, m := range p.Mounts {
			readable = append(readable, m.Source)
		}
		env["PATH"] = sandboxPath(os.Getenv("PATH"), readable, defaultPath())
	}
	for _, k := range []string{"LANG", "LC_ALL"} {
		if v := os.Getenv(k); v != "" && env[k] == "" {
			env[k] = v
		}
	}
	if env["LANG"] == "" {
		env["LANG"] = "C.UTF-8"
	}
	// HOME and TMPDIR are the sandbox's, whatever the caller assumed (a
	// container path such as /work does not exist here).
	env["HOME"] = workdir
	env["TMPDIR"] = tmpInside(p.Tmp)
	// Python writes no __pycache__ beside the code it runs: in a repository
	// that is litter a commit would pick up.
	if env["PYTHONDONTWRITEBYTECODE"] == "" {
		env["PYTHONDONTWRITEBYTECODE"] = "1"
	}
	return env
}

// homeCaches points the cache, config and data directories of the common
// tools at the separate HOME, as their own defaults would, so one that reads
// the variable first (XDG clients, npm, pip) and one that falls back to HOME
// land in the same place. The caller's own values win.
func homeCaches(env map[string]string, home string) {
	for k, v := range map[string]string{
		"XDG_CACHE_HOME":   filepath.Join(home, ".cache"),
		"XDG_CONFIG_HOME":  filepath.Join(home, ".config"),
		"XDG_DATA_HOME":    filepath.Join(home, ".local", "share"),
		"npm_config_cache": filepath.Join(home, ".npm"),
		"PIP_CACHE_DIR":    filepath.Join(home, ".cache", "pip"),
	} {
		if env[k] == "" {
			env[k] = v
		}
	}
}

// gitIdentity gives git a global config naming name <email>: the host's
// ~/.gitconfig is not readable here, and without an identity git refuses to
// commit. A repository's own user.name still wins (global config is below
// it), and a .gitconfig the agent keeps in its HOME (the workdir) replaces
// this one entirely.
func gitIdentity(env map[string]string, tmp, hostWorkdir, name, email string) {
	if env["GIT_CONFIG_GLOBAL"] != "" {
		return
	}
	if _, err := os.Lstat(filepath.Join(hostWorkdir, ".gitconfig")); !errors.Is(err, os.ErrNotExist) {
		return
	}
	if os.WriteFile(filepath.Join(tmp, ".gitconfig"), []byte("[user]\n\tname = "+name+"\n\temail = "+email+"\n"), 0o600) == nil {
		env["GIT_CONFIG_GLOBAL"] = filepath.Join(tmpInside(tmp), ".gitconfig")
	}
}

// proxyEnv points every common client at the egress proxy. NO_PROXY keeps
// what serverEnv set (loopback, for the command's own servers): a direct
// connection anywhere else is refused by the sandbox anyway.
func proxyEnv(env map[string]string, url string) {
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		env[k] = url
	}
	env["no_proxy"] = env["NO_PROXY"]
	// Node's fetch reads the proxy variables only when told to (Node 24+).
	env["NODE_USE_ENV_PROXY"] = "1"
}

func envList(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

// listenLoopback opens the egress proxy listener the sandbox may reach.
func listenLoopback() (net.Listener, int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, 0, err
	}
	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

// helperPath is this binary, when it dispatches HelperArg.
func helperPath() (string, error) {
	if !helperLinked.Load() {
		return "", fmt.Errorf("%w: this binary does not serve the sandbox helper (osbox.MaybeRunHelper was not called). Nothing ran", ErrUnavailable)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("%w: %v. Nothing ran", ErrUnavailable, err)
	}
	return exe, nil
}

// noteReader appends the call's egress denials to the command's stderr once
// the command has closed it.
type noteReader struct {
	io.ReadCloser
	note func() string
	tail *strings.Reader
	once sync.Once
}

func (r *noteReader) Read(b []byte) (int, error) {
	if r.tail == nil {
		n, err := r.ReadCloser.Read(b)
		if err != io.EOF {
			return n, err
		}
		r.once.Do(func() { r.tail = strings.NewReader(r.note()) })
		if n > 0 {
			return n, nil
		}
	}
	return r.tail.Read(b)
}

// callToken is a new call's token, tagged with its runtime's data dir when
// Options.Owner names one (ReapOrphans).
func (s *Sandbox) callToken() string {
	if tag := OwnerTag(s.opts.DataDir); tag != "" {
		return tag + "." + randomToken()
	}
	return randomToken()
}

// randomToken is a call's token: 128 random bits, so no other process carries
// it by chance.
func randomToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("osbox: no randomness: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// HostPaths reports that commands see every mount at its host path
// (agentcore.HostPathSandbox): Seatbelt confines paths but cannot move them,
// while Linux binds each mount at its target.
func (s *Sandbox) HostPaths() bool { return runtime.GOOS != "linux" }
