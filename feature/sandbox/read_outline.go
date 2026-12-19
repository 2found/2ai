package sandbox

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ReadFileOption configures read.
type ReadFileOption func(*ReadFileTool)

// WithReadLineCap bounds a read that names no limit to n lines from its
// offset, as Claude Code's Read stops at 2000: a whole 40 KB source file in
// every look costs context on each later turn, when the model mostly needs
// one function. A read past the cap ends with where to continue and an
// outline of the lines it did not show (each unindented line, with its
// number), so the next read can go straight to the right place. A read
// that gives limit is never capped by it. n <= 0 is no cap (the default).
func WithReadLineCap(n int) ReadFileOption {
	return func(t *ReadFileTool) { t.lineCap = max(n, 0) }
}

func (t *ReadFileTool) limitDescription() string {
	if t.lineCap > 0 {
		return fmt.Sprintf("Maximum number of lines to return. Defaults to %d, then an outline of the rest.", t.lineCap)
	}
	return "Maximum number of lines to return. Defaults to the whole file (capped for size)."
}

const (
	// outlineMax bounds the outline's entries; outlineWidth each entry.
	outlineMax   = 60
	outlineWidth = 120
)

// outline lists the lines of a capped read that it did not show and that
// start a top-level block: unindented lines that begin with a letter, a
// digit, "_", "@", "$" or "#" (a declaration, a heading, a key), never a
// closing bracket or a blank. It reads no syntax, so it suits any language.
func outline(lines []string, start, last, budget int) string {
	var picked []string
	more := 0
	for i, line := range lines {
		n := i + 1
		if n >= start && n <= last {
			continue
		}
		r, _ := utf8.DecodeRuneInString(line)
		if line == "" || !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_@$#", r)) {
			continue
		}
		if len(picked) == outlineMax {
			more++
			continue
		}
		picked = append(picked, fmt.Sprintf("%6d: %s", n, clampUTF8(strings.TrimRightFunc(line, unicode.IsSpace), outlineWidth)))
	}
	if len(picked) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n[A read without limit shows at most %d lines. Outline of the lines not shown (unindented lines, by number):]\n", budget)
	b.WriteString(strings.Join(picked, "\n"))
	if more > 0 {
		fmt.Fprintf(&b, "\n[... and %d more]", more)
	}
	return b.String()
}
