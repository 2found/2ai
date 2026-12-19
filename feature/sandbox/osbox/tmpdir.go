package osbox

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
)

// keptTmpName is the folder in a workspace's separate home where the
// toolchain lookup caches of its calls are kept.
const keptTmpName = ".tmp"

// keptTmpPrefixes name the TMPDIR files a call hands to the next: lookup
// caches a toolchain rebuilds from scratch when they are missing. xcrun keeps
// xcrun_db there, behind every cc, clang and make on macOS; a fresh TMPDIR
// each call rebuilt it every time (2-26 s per build against 0.01-0.3 s on the
// host).
var keptTmpPrefixes = []string{"xcrun_db"}

// keptTmpMax bounds one kept file; a larger one is not a lookup cache.
const keptTmpMax = 1 << 20

// keepTmp carries the lookup caches of a workspace with a separate home from
// one call to the next. TMPDIR stays the call's private tmp, removed after it,
// so a build a timeout killed leaves nothing behind and nothing counts toward
// the workspace's quota: keeping the whole TMPDIR filled a 2 GiB scratch with
// a killed go test's work folders, and every later write was refused. Before
// the call the kept files are copied from <home>/.tmp into the private tmp;
// after it, those the call left are copied back (cleanup runs before the tmp
// is removed). Only regular files named by keptTmpPrefixes, at most
// keptTmpMax each, move; both folders are opened through an os.Root, so a
// link the command left is never followed on the host and a pipe never
// blocks the host. Both folders were already the call's to write.
func keepTmp(home, tmp string) (after func()) {
	copyKept(home, keptTmpName, tmp, "")
	return func() { copyKept(tmp, "", home, keptTmpName) }
}

func copyKept(fromRoot, fromDir, toRoot, toDir string) {
	src, err := openDir(fromRoot, fromDir, false)
	if err != nil {
		return
	}
	defer src.Close()
	entries, err := fs.ReadDir(src.FS(), ".")
	if err != nil {
		return
	}
	var dst *os.Root
	for _, e := range entries {
		if !e.Type().IsRegular() || !kept(e.Name()) {
			continue
		}
		data, ok := readKept(src, e.Name())
		if !ok {
			continue
		}
		if dst == nil {
			if dst, err = openDir(toRoot, toDir, true); err != nil {
				return
			}
			defer dst.Close()
		}
		writeKept(dst, e.Name(), data)
	}
}

// openDir opens dir under root (root itself when dir is ""), making it when
// make is set; a link or a file in its place is refused.
func openDir(root, dir string, make bool) (*os.Root, error) {
	r, err := os.OpenRoot(root)
	if err != nil || dir == "" {
		return r, err
	}
	defer r.Close()
	if make {
		if err := r.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	if info, err := r.Lstat(dir); err != nil || !info.IsDir() {
		return nil, errors.New("not a directory")
	}
	return r.OpenRoot(dir)
}

func kept(name string) bool {
	for _, p := range keptTmpPrefixes {
		if strings.HasPrefix(name, p) && !strings.ContainsAny(name, `/\`) {
			return true
		}
	}
	return false
}

// readKept reads a regular file of at most keptTmpMax bytes, never waiting on
// a pipe that took its place.
func readKept(r *os.Root, name string) ([]byte, bool) {
	f, err := r.OpenFile(name, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > keptTmpMax {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, keptTmpMax+1))
	return data, err == nil && len(data) <= keptTmpMax
}

// writeKept replaces name with data: whatever was there (a link included) is
// removed first, and the file is created new (O_EXCL never follows a link).
func writeKept(r *os.Root, name string, data []byte) {
	_ = r.Remove(name)
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr != nil || cerr != nil {
		_ = r.Remove(name)
	}
}
