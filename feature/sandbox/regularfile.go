package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// A read must never block. Opening a named pipe for reading waits, inside
// openat, until another process opens the other end, and nothing a context can
// do reaches a thread parked there. A model with a shell can run `mkfifo x`, so
// "the workspace holds only files" is not an assumption the file tools may make.
//
// openRegular is the one way hostFS opens a workspace file to read it. It opens
// with O_NONBLOCK, which makes the open of a FIFO or a device return at once,
// then looks at the opened handle (never at the path: a swap between a stat and
// an open would put the check on the wrong file) and refuses anything that is
// not a regular file. O_NONBLOCK does nothing to a read of a regular file.

// notRegularError reports a workspace path that is a pipe, socket or device.
type notRegularError string

func (e notRegularError) Error() string { return string(e) + " is not a regular file" }

// isNotRegular reports whether err came from openRegular refusing a file kind.
func isNotRegular(err error) bool {
	var target notRegularError
	return errors.As(err, &target)
}

// openRegular opens name inside root for reading. It returns the open file and
// its fstat. A regular file or a directory comes back open (a directory never
// blocks, and the callers keep their own behaviour for one); any other kind is
// closed and refused with a notRegularError.
func openRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		_ = f.Close()
		return nil, nil, notRegularError(filepath.ToSlash(name))
	}
	return f, info, nil
}

// readRegular returns the whole contents of name, refusing a non-regular file
// without ever blocking on it. A directory fails on the read, as it always did.
func readRegular(ctx context.Context, root *os.Root, name string) ([]byte, error) {
	f, info, err := openRegular(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var buf bytes.Buffer
	buf.Grow(int(min(info.Size(), 1<<30)) + 512)
	_, err = buf.ReadFrom(f)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// readIfSmall is the ReadEach read: the contents of name when it is a regular
// file of at most maxBytes, nil for anything else (a pipe, a directory, a file
// that cannot be opened or grew past the limit while being read).
func readIfSmall(ctx context.Context, root *os.Root, name string, maxBytes int64) []byte {
	f, info, err := openRegular(root, name)
	if err != nil {
		return nil
	}
	defer f.Close()
	if !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(int(info.Size()) + 1)
	if _, err := buf.ReadFrom(io.LimitReader(f, maxBytes+1)); err != nil || int64(buf.Len()) > maxBytes || ctx.Err() != nil {
		return nil
	}
	return buf.Bytes()
}
