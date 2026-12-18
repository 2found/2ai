package osbox

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Mount is one host directory the call sees: Source on the host, Target
// inside the sandbox. On macOS Seatbelt cannot remap a path, so the command
// runs against Source and Target only renames what the caller asked for
// (workdir, HOME); on Linux bubblewrap binds Source at Target.
type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
}

// Policy is everything one sandboxed call may touch, in real host paths
// (symlinks resolved: Seatbelt matches the path the kernel sees).
type Policy struct {
	// Read are the read-only roots: system and toolchain directories plus
	// Options.ReadAllow.
	Read []string
	// Mounts are the caller's mounts (the agent's workspace).
	Mounts []Mount
	// Tmp is the call's private temporary directory, writable.
	Tmp string
	// Protected are paths inside writable mounts the sandbox may read but
	// never create, change or remove: the host's runtime dir and the git
	// files a host tool would execute (.git/hooks, .git/config, a .git file).
	Protected []string
	// ProxyPort is the loopback port of the call's egress proxy (macOS); 0
	// means offline.
	ProxyPort int
	// ServerPorts are the loopback ports the call's servers may listen on
	// and its clients may connect to (macOS; on Linux the call has a network
	// namespace of its own, so every port is its own).
	ServerPorts []int
	// SharedNet means the call runs inside its workspace's network namespace
	// (Linux), entered before bubblewrap, so bubblewrap makes no new one and
	// maps the command back to the runtime's user (UID, GID).
	SharedNet bool
	UID, GID  int
}

// darwinReadRoots are the macOS system and toolchain trees a command may
// read: the binaries, libraries, the dyld shared cache (under /System),
// Homebrew, the developer tools, /etc (certificates, resolver and the
// passwd database) and the time zone database. Not $HOME and not the
// runtime's data directory: those hold secrets.
var darwinReadRoots = []string{
	"/usr", "/bin", "/sbin", "/System", "/Library/Apple", "/Library/Developer", "/Library/Frameworks",
	"/opt/homebrew", "/private/etc", "/private/var/db/timezone", "/private/var/select", "/private/var/db/xcode_select_link", "/dev",
}

// linuxReadRoots are the Linux system trees bubblewrap binds read-only. A
// merged-/usr symlink (/bin -> usr/bin) is recreated as a symlink.
var linuxReadRoots = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/etc", "/nix/store"}

// protectedPaths lists what to protect in a writable mount at root: the
// runtime dir when there is one (the caller creates it first, so it exists),
// .git/hooks and an existing .git/config when .git is a directory, and .git
// itself when it is a file (a worktree's pointer to its repository). Every
// path returned exists: bubblewrap protects a path by binding it read-only
// over itself.
func protectedPaths(root, runtimeDir string) []string {
	var out []string
	if runtimeDir != "" {
		out = append(out, filepath.Join(root, runtimeDir))
	}
	info, err := os.Lstat(filepath.Join(root, ".git"))
	switch {
	case err != nil:
	case info.IsDir():
		// hooks/ is created when missing, so the command cannot create it.
		_ = os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o755)
		out = append(out, filepath.Join(root, ".git", "hooks"))
		if _, err := os.Lstat(filepath.Join(root, ".git", "config")); err == nil {
			out = append(out, filepath.Join(root, ".git", "config"))
		}
	default:
		out = append(out, filepath.Join(root, ".git"))
	}
	return out
}

// grantProtected lists what a granted folder keeps read-only: the paths of
// protectedPaths that already exist, at the folder's root and in every git
// repository found inside it (a granted ~/projects holds many). Nothing is
// created in someone's folder (a workspace's runtime dir and .git/hooks are
// made for the host; a granted folder is not the host's), so a hook or a
// runtime file made later is the one thing a command could add there. The
// walk is bounded (grantWalkDepth levels, grantWalkDirs folders) and skips
// dependency trees; every path returned exists.
func grantProtected(root, runtimeDir string) []string {
	var out []string
	add := func(p string) {
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	protect := func(dir string) {
		if runtimeDir != "" {
			add(filepath.Join(dir, runtimeDir))
		}
		info, err := os.Lstat(filepath.Join(dir, ".git"))
		switch {
		case err != nil:
		case info.IsDir():
			add(filepath.Join(dir, ".git", "hooks"))
			add(filepath.Join(dir, ".git", "config"))
		default:
			add(filepath.Join(dir, ".git"))
		}
	}
	type level struct {
		dir   string
		depth int
	}
	queue, seen := []level{{root, 0}}, 0
	for len(queue) > 0 && seen < grantWalkDirs {
		at := queue[0]
		queue = queue[1:]
		seen++
		protect(at.dir)
		if at.depth == grantWalkDepth {
			continue
		}
		entries, err := os.ReadDir(at.dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() && !grantWalkSkip[e.Name()] && e.Name() != runtimeDir {
				queue = append(queue, level{filepath.Join(at.dir, e.Name()), at.depth + 1})
			}
		}
	}
	return out
}

// grantWalkDepth and grantWalkDirs bound the search for repositories inside a
// granted folder; grantWalkSkip are trees that hold no repository of the
// person's own (or are the repository's own data).
const (
	grantWalkDepth = 4
	grantWalkDirs  = 4000
)

var grantWalkSkip = map[string]bool{".git": true, "node_modules": true, "vendor": true, ".venv": true, "venv": true, "target": true, "dist": true, "build": true, ".next": true, ".cache": true}

// writableFolder resolves one WriteAllow entry to the folder the kernel sees,
// or reports false for a path that is not an existing folder or that a grant
// may never name: the whole disk, the home or a folder that holds it.
func writableFolder(entry string) (string, bool) {
	entry = expandHome(strings.TrimSpace(entry))
	if !filepath.IsAbs(entry) {
		return "", false
	}
	if info, err := os.Stat(entry); err != nil || !info.IsDir() {
		return "", false
	}
	real := realPath(entry)
	if real == "/" {
		return "", false
	}
	if home, err := os.UserHomeDir(); err == nil && (real == realPath(home) || within(realPath(home), real)) {
		return "", false
	}
	return real, true
}

// gitReadRoots are the directories a worktree at root needs to read for git
// to work in it: the repository's common git dir, found through the "gitdir:"
// pointer of the .git file and the worktree's commondir. They are read-only
// roots, so a sandboxed git can log, diff and status but change nothing in
// the repository; commits are made by the host. Nothing when .git is a
// directory (an ordinary clone) or absent.
func gitReadRoots(root string) []string {
	data, err := readPointer(filepath.Join(root, ".git"))
	if err != nil {
		return nil
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return nil
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	dir = realPath(dir)
	// The pointer is the workspace's own file, which a command in a plain
	// scratch could write: follow it only to a real worktree folder, one whose
	// gitdir file names this workspace back. Anything else grants no read.
	back, err := readPointer(filepath.Join(dir, "gitdir"))
	if err != nil || realPath(filepath.Dir(strings.TrimSpace(string(back)))) != realPath(root) {
		return nil
	}
	out := []string{dir}
	if raw, err := readPointer(filepath.Join(dir, "commondir")); err == nil {
		common := strings.TrimSpace(string(raw))
		if !filepath.IsAbs(common) {
			common = filepath.Join(dir, common)
		}
		if info, err := os.Stat(common); err == nil && info.IsDir() {
			out = []string{realPath(common)} // contains dir
		}
	}
	return out
}

// realPath is p with symlinks resolved; a path that does not exist is
// returned cleaned and absolute.
func realPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// expandHome turns a leading "~/" into the runtime user's home directory.
func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

// within reports whether p is root or below it.
func within(p, root string) bool {
	if root == "/" {
		return strings.HasPrefix(p, "/")
	}
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// sandboxPath filters the host PATH to directories the sandbox can read
// (anything else only makes a lookup fail more slowly) and appends the
// system defaults it lacks.
func sandboxPath(hostPath string, readable []string, defaults []string) string {
	var out []string
	add := func(dir string) {
		if dir == "" || !filepath.IsAbs(dir) || slices.Contains(out, dir) {
			return
		}
		real := realPath(dir)
		if info, err := os.Stat(real); err != nil || !info.IsDir() {
			return
		}
		if slices.ContainsFunc(readable, func(root string) bool { return within(real, root) }) {
			out = append(out, dir)
		}
	}
	for _, dir := range filepath.SplitList(hostPath) {
		add(dir)
	}
	for _, dir := range defaults {
		add(dir)
	}
	return strings.Join(out, string(filepath.ListSeparator))
}

// sbString quotes s as an SBPL string literal.
func sbString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// Seatbelt renders p as a macOS sandbox profile (SBPL). Everything is denied
// unless allowed below: reading file contents is limited to the read roots,
// the mounts and the private tmp (metadata stays readable, so path lookups
// and realpath work); writing to the writable mounts minus the protected
// paths, and the private tmp; the network to the call's egress proxy on
// loopback. Mach services are limited to user lookup, logging and
// notifications: no keychain, no launchd jobs, no pasteboard.
func Seatbelt(p Policy) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(deny default)\n")
	b.WriteString("(allow process-exec)\n(allow process-fork)\n")
	b.WriteString("(allow signal (target same-sandbox))\n(allow process-info* (target same-sandbox))\n")
	b.WriteString("(allow sysctl-read)\n(allow file-read-metadata)\n")
	b.WriteString("(allow ipc-posix-sem)\n(allow pseudo-tty)\n")
	b.WriteString("(allow mach-lookup (global-name \"com.apple.system.opendirectoryd.libinfo\") (global-name \"com.apple.system.logger\") (global-name \"com.apple.system.notification_center\") (global-name \"com.apple.trustd.agent\"))\n")
	b.WriteString("(allow file-read* (literal \"/\")")
	for _, r := range p.Read {
		fmt.Fprintf(&b, " (subpath %s)", sbString(r))
	}
	for _, m := range p.Mounts {
		fmt.Fprintf(&b, " (subpath %s)", sbString(m.Source))
	}
	if p.Tmp != "" {
		fmt.Fprintf(&b, " (subpath %s)", sbString(p.Tmp))
	}
	b.WriteString(")\n")
	b.WriteString("(allow file-write*")
	for _, m := range p.Mounts {
		if m.ReadOnly {
			continue
		}
		var deny []string
		for _, x := range p.Protected {
			if within(x, m.Source) {
				deny = append(deny, fmt.Sprintf("(require-not (subpath %s))", sbString(x)))
			}
		}
		if len(deny) == 0 {
			fmt.Fprintf(&b, " (subpath %s)", sbString(m.Source))
			continue
		}
		fmt.Fprintf(&b, " (require-all (subpath %s) %s)", sbString(m.Source), strings.Join(deny, " "))
	}
	if p.Tmp != "" {
		fmt.Fprintf(&b, " (subpath %s)", sbString(p.Tmp))
	}
	b.WriteString(" (literal \"/dev/null\") (literal \"/dev/zero\") (literal \"/dev/tty\") (literal \"/dev/dtracehelper\"))\n")
	b.WriteString("(allow file-ioctl (literal \"/dev/null\") (literal \"/dev/zero\") (literal \"/dev/tty\") (literal \"/dev/dtracehelper\"))\n")
	if p.ProxyPort > 0 {
		fmt.Fprintf(&b, "(allow network-outbound (remote ip \"localhost:%d\"))\n", p.ProxyPort)
	}
	// Seatbelt checks a bind as network-inbound on the local address, and
	// its "localhost" there also matches the wildcard address: a server on
	// one of these ports can bind 0.0.0.0 (a host's docs should say so).
	for _, port := range p.ServerPorts {
		fmt.Fprintf(&b, "(allow network-inbound (local ip \"localhost:%d\"))\n(allow network-outbound (remote ip \"localhost:%d\"))\n", port, port)
	}
	return b.String()
}

// Linux paths inside the sandbox for the helper and the proxy socket.
const (
	sandboxHelper = "/run/osbox/helper"
	sandboxSocket = "/run/osbox/egress.sock"
	// sandboxProxy is where the in-sandbox bridge listens for the command.
	sandboxProxy = "127.0.0.1:3128"
	// sandboxProxyAny is the bridge in a shared namespace: any free port,
	// which the helper writes into the proxy variables.
	sandboxProxyAny = "127.0.0.1:0"
)

// readRoot is one system root as found on the host: a directory to bind, or
// a symlink (merged /usr) to recreate.
type readRoot struct {
	Path string
	Link string // symlink target, "" for a directory
}

// bwrapArgs renders p as bubblewrap arguments (everything before the
// command). Every namespace is new (user, pid, net, ipc, uts, cgroup), so
// the command has only loopback, sees only its own processes and cannot
// signal the runtime. The root is an empty tmpfs: system roots bound
// read-only, /proc and a minimal /dev, the private tmp at /tmp, the mounts
// at their targets and each protected path bound read-only over itself.
// helper and socket, when set, are the host paths of the helper binary and
// the egress proxy socket.
func bwrapArgs(p Policy, roots []readRoot, helper, socket, workdir string, env map[string]string) []string {
	// --cap-drop ALL: a runtime started as root would otherwise hand the
	// command every capability of its namespaces.
	args := []string{"--unshare-all", "--cap-drop", "ALL", "--die-with-parent", "--new-session", "--clearenv"}
	if p.SharedNet {
		// Every namespace but the network, and a user namespace whose user is
		// the runtime's (the holder's namespace maps it to root).
		args = []string{"--unshare-user", "--unshare-ipc", "--unshare-pid", "--unshare-uts", "--unshare-cgroup-try",
			"--uid", strconv.Itoa(p.UID), "--gid", strconv.Itoa(p.GID), "--cap-drop", "ALL", "--die-with-parent", "--new-session", "--clearenv"}
	}
	for _, r := range roots {
		if r.Link != "" {
			args = append(args, "--symlink", r.Link, r.Path)
			continue
		}
		args = append(args, "--ro-bind", r.Path, r.Path)
	}
	readRoot := func(r string) {
		if slices.ContainsFunc(roots, func(x readRoot) bool { return x.Path == r }) {
			return
		}
		args = append(args, "--ro-bind-try", r, r)
	}
	// A root under /tmp is bound after the private /tmp, which would hide it.
	for _, r := range p.Read {
		if !within(r, "/tmp") {
			readRoot(r)
		}
	}
	args = append(args, "--proc", "/proc", "--dev", "/dev")
	if p.Tmp != "" {
		args = append(args, "--bind", p.Tmp, "/tmp")
	}
	for _, r := range p.Read {
		if within(r, "/tmp") {
			readRoot(r)
		}
	}
	for _, m := range p.Mounts {
		flag := "--bind"
		if m.ReadOnly {
			flag = "--ro-bind"
		}
		args = append(args, flag, m.Source, m.Target)
	}
	for _, x := range p.Protected {
		for _, m := range p.Mounts {
			if !m.ReadOnly && within(x, m.Source) {
				rel, _ := filepath.Rel(m.Source, x)
				args = append(args, "--ro-bind", x, filepath.Join(m.Target, rel))
			}
		}
	}
	if helper != "" {
		args = append(args, "--ro-bind", helper, sandboxHelper)
	}
	if socket != "" {
		args = append(args, "--bind", socket, sandboxSocket)
	}
	// The tmpfs root itself stays read-only: nothing may be created
	// beside the mounts (and fill memory).
	args = append(args, "--remount-ro", "/", "--chdir", workdir)
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		args = append(args, "--setenv", k, env[k])
	}
	return args
}
