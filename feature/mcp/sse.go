package mcp

import (
	"bufio"
	"io"
	"strings"
)

// sseReader parses a text/event-stream body into data payloads.
type sseReader struct {
	r *bufio.Reader
}

func newSSEReader(r io.Reader) *sseReader { return &sseReader{r: bufio.NewReaderSize(r, 64<<10)} }

// next returns the data of the next event that has any. Comment lines, ids,
// retry hints and priming events with empty data are skipped. It returns
// io.EOF when the stream ends; an event still being built at EOF is delivered
// first, as the SSE spec says to discard it only when no blank line follows,
// but servers that close right after the last data line are common.
func (s *sseReader) next() (string, error) {
	var data []string
	for {
		line, err := s.r.ReadString('\n')
		if len(line) > 0 || err == nil {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if len(data) > 0 {
					return strings.Join(data, "\n"), nil
				}
			case strings.HasPrefix(line, ":"):
			default:
				field, value, _ := strings.Cut(line, ":")
				value = strings.TrimPrefix(value, " ")
				if field == "data" {
					data = append(data, value)
				}
			}
		}
		if err != nil {
			if len(data) > 0 {
				return strings.Join(data, "\n"), nil
			}
			return "", err
		}
	}
}
