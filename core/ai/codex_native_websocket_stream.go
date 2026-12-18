package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/2found/2ai/core/ai/jscompat"

	"golang.org/x/text/encoding/unicode"
)

type codexProtocolError struct {
	Message string
	Payload string
	Cause   error
}

func (e *codexProtocolError) Error() string { return e.Message }
func (e *codexProtocolError) Unwrap() error { return e.Cause }

// codexWebSocketCloseError keeps protocol metadata available to transport retry policy.
type codexWebSocketCloseError struct {
	message  string
	Code     *float64
	Reason   *string
	WasClean *bool
}

func (e *codexWebSocketCloseError) Error() string { return e.message }
func codexSocketCloseError(raw json.RawMessage) error {
	var event map[string]json.RawMessage
	if json.Unmarshal(raw, &event) != nil || event == nil {
		return errors.New("WebSocket closed")
	}
	e := &codexWebSocketCloseError{message: "WebSocket closed"}
	if json.Unmarshal(event["code"], &e.Code) != nil {
		e.Code = nil
	}
	if json.Unmarshal(event["reason"], &e.Reason) != nil {
		e.Reason = nil
	}
	if json.Unmarshal(event["wasClean"], &e.WasClean) != nil {
		e.WasClean = nil
	}
	if e.Code != nil {
		e.message += " " + strconv.FormatFloat(*e.Code, 'f', -1, 64)
	}
	if e.Reason != nil && *e.Reason != "" {
		e.message += " " + *e.Reason
	} else {
		e.Reason = nil
		if e.Code != nil && *e.Code == 1009 {
			e.message += " message too big"
		}
	}
	e.message = strings.TrimFunc(e.message, jscompat.IsWhitespace)
	return e
}

// One parser owns one response. Transport listeners feed it while run drains the
// queue; it never closes a reusable socket on normal response completion.
type codexWebSocketParser struct {
	mu              sync.Mutex
	queue           []json.RawMessage
	done, completed bool
	failed          error
	wake            chan struct{}
}

func newCodexWebSocketParser() *codexWebSocketParser {
	return &codexWebSocketParser{wake: make(chan struct{}, 1)}
}
func (p *codexWebSocketParser) notify() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}
func (p *codexWebSocketParser) message(data []byte, binary bool) {
	if binary {
		data, _ = unicode.UTF8BOM.NewDecoder().Bytes(data)
	}
	if len(data) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !json.Valid(data) || strings.TrimSpace(string(data)) == "null" {
		var value any
		cause := json.Unmarshal(data, &value)
		if cause == nil {
			cause = errors.New("Cannot read properties of null (reading 'type')")
		}
		p.failed = &codexProtocolError{Message: "Invalid Codex WebSocket JSON: " + cause.Error(), Payload: string(data), Cause: cause}
		p.done = true
		p.notify()
		return
	}
	var object map[string]json.RawMessage
	_ = json.Unmarshal(data, &object)
	var kind string
	_ = json.Unmarshal(object["type"], &kind)
	if kind == "response.completed" || kind == "response.done" || kind == "response.incomplete" {
		p.completed = true
		p.done = true
	}
	p.queue = append(p.queue, append(json.RawMessage(nil), data...))
	p.notify()
}
func (p *codexWebSocketParser) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failed = err
	p.done = true
	p.notify()
}
func (p *codexWebSocketParser) closed(event json.RawMessage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.completed && p.failed == nil {
		p.failed = codexSocketCloseError(event)
	}
	p.done = true
	p.notify()
}

// codexFirstEvent is the first-token deadline of a WebSocket request: when
// the first event must have arrived, and the budget it was given. Zero means
// none.
type codexFirstEvent struct {
	at     time.Time
	budget time.Duration
}

// codexEventWait is how long the parser waits for the next event and the
// failure when none comes. An explicit idle (timeoutMs) keeps Pi's own error;
// without one the stream gets the idle deadline of every streamed request.
// Before the first event the first-token deadline applies when it is sooner.
func codexEventWait(idle time.Duration, first codexFirstEvent, seen bool) (time.Duration, error) {
	var failure error
	if idle <= 0 && streamIdleTimeout > 0 {
		stage := stageNextEvent
		if !seen {
			stage = stageFirstEvent
		}
		idle, failure = streamIdleTimeout, &noResponseError{wait: streamIdleTimeout, stage: stage}
	}
	if !seen && first.budget > 0 {
		if remaining := max(time.Until(first.at), time.Nanosecond); idle <= 0 || remaining < idle {
			return remaining, &noResponseError{wait: first.budget, stage: stageFirstEvent}
		}
	}
	return idle, failure
}

func (p *codexWebSocketParser) run(ctx context.Context, idle time.Duration, first codexFirstEvent, closeSocket func(), consume func(json.RawMessage) (bool, error)) error {
	seen := false
	for {
		if ctx.Err() != nil {
			return errors.New("Request was aborted")
		}
		p.mu.Lock()
		if len(p.queue) > 0 {
			event := p.queue[0]
			p.queue[0] = nil
			p.queue = p.queue[1:]
			p.mu.Unlock()
			seen = true
			stop, err := consume(event)
			if err != nil || stop {
				return err
			}
			continue
		}
		done, completed, failed := p.done, p.completed, p.failed
		// Drop notifications for events already drained before arming the idle timer.
		select {
		case <-p.wake:
		default:
		}
		p.mu.Unlock()
		if done {
			if failed != nil {
				return failed
			}
			if !completed {
				return errors.New("WebSocket stream closed before response.completed")
			}
			return nil
		}
		var timer *time.Timer
		var timeout <-chan time.Time
		wait, failure := codexEventWait(idle, first, seen)
		if wait > 0 {
			timer = time.NewTimer(wait)
			timeout = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return errors.New("Request was aborted")
		case <-p.wake:
			if timer != nil {
				timer.Stop()
			}
		case <-timeout:
			err := failure
			if err == nil {
				err = fmt.Errorf("WebSocket idle timeout after %sms", strconv.FormatFloat(float64(idle)/float64(time.Millisecond), 'f', -1, 64))
			}
			p.fail(err)
			if closeSocket != nil {
				closeSocket()
			}
			return err
		}
	}
}
