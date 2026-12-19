package sandbox

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// sourceFile is n lines of a Go-like file: a func every 50 lines, bodies
// indented, a closing brace after each.
func sourceFile(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		switch {
		case i%50 == 1:
			fmt.Fprintf(&b, "func f%d() {\n", i/50)
		case i%50 == 0:
			b.WriteString("}\n")
		default:
			fmt.Fprintf(&b, "\tx := %d\n", i)
		}
	}
	return b.String()
}

// TestReadLineCapShowsHeadAndOutline: with a cap, a read without limit of a
// longer file shows the first lines, says where to continue, and outlines
// the rest by line number; a read that names limit, or of a short file, is
// what it was.
func TestReadLineCapShowsHeadAndOutline(t *testing.T) {
	ws := mustWorkspace(t)
	mustWrite(t, ws, "big.go", sourceFile(1000))
	mustWrite(t, ws, "small.go", sourceFile(80))
	read := NewReadFileTool(nil, ws, WithReadLineCap(100))

	out, err := read.Run(context.Background(), `{"path":"big.go"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lines: 1000", "truncated: true", "   100\t}", "Use offset=101 to continue.", "A read without limit shows at most 100 lines", "   151: func f3() {", "   951: func f19() {"} {
		if !strings.Contains(out, want) {
			t.Fatalf("capped read lacks %q:\n%s", want, out)
		}
	}
	for _, not := range []string{"   101\t", "x := 150", "    51: func f1() {", ": }"} {
		if strings.Contains(out, not) {
			t.Fatalf("capped read shows %q:\n%s", not, out)
		}
	}
	if p := ws.partialRead("big.go"); p == "" {
		t.Fatal("a capped read was not recorded as partial")
	}

	out, err = read.Run(context.Background(), `{"path":"big.go","offset":901}`)
	if err != nil || !strings.Contains(out, "  1000\t}") || strings.Contains(out, "outline") || strings.Contains(out, "Outline") {
		t.Fatalf("a read from offset 901 to the end: err=%v\n%s", err, out)
	}

	out, err = read.Run(context.Background(), `{"path":"big.go","limit":500}`)
	if err != nil || !strings.Contains(out, "   500\t}") || strings.Contains(out, "Outline") {
		t.Fatalf("limit 500: err=%v\n%s", err, out)
	}

	out, err = read.Run(context.Background(), `{"path":"small.go"}`)
	if err != nil || strings.Contains(out, "truncated") || !strings.Contains(out, "    80\t\tx := 80") {
		t.Fatalf("short file: err=%v\n%s", err, out)
	}

	whole, err := NewReadFileTool(nil, ws).Run(context.Background(), `{"path":"big.go"}`)
	if err != nil || strings.Contains(whole, "truncated") || !strings.Contains(whole, "  1000\t}") {
		t.Fatalf("no cap: err=%v", err)
	}
}

// TestReadOutlineIsBounded: the outline of a file with many top-level lines
// lists outlineMax of them and counts the rest.
func TestReadOutlineIsBounded(t *testing.T) {
	ws := mustWorkspace(t)
	var b strings.Builder
	for i := 1; i <= 400; i++ {
		fmt.Fprintf(&b, "key%d: %s\n", i, strings.Repeat("v", 300))
	}
	mustWrite(t, ws, "conf.yaml", b.String())
	out, err := NewReadFileTool(nil, ws, WithReadLineCap(10)).Run(context.Background(), `{"path":"conf.yaml"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, ": key"); got != outlineMax {
		t.Fatalf("outline entries = %d, want %d", got, outlineMax)
	}
	_, tail, _ := strings.Cut(out, "Outline of")
	if !strings.Contains(out, fmt.Sprintf("[... and %d more]", 390-outlineMax)) || strings.Contains(tail, strings.Repeat("v", outlineWidth)) {
		t.Fatalf("outline not bounded:\n%s", out[len(out)-400:])
	}
}
