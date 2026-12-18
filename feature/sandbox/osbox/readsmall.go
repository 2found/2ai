package osbox

import (
	"io"
	"os"
)

// maxPointerBytes bounds a git pointer file (.git, gitdir, commondir); each
// holds one path.
const maxPointerBytes = 64 * 1024

// readPointer reads a small git pointer file without ever blocking on it. The
// workspace owns .git, and a command in it can `mkfifo .git`; os.ReadFile would
// then park the runtime in openat until something opened the other end. The
// open is non-blocking and the handle, not the path, is checked to be a regular
// file. Anything else, or anything over the bound, reads as absent.
func readPointer(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxPointerBytes {
		return nil, os.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(f, maxPointerBytes))
}
