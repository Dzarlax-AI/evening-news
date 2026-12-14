package topicshadow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Never retain a transport error: URL, headers and response bodies are private.
type indexFailure struct {
	message, code string
	retry         bool
	after         time.Duration
}

func (e *indexFailure) Error() string { return e.message }

// IndexFailure exposes only bounded diagnostic fields. Retry policy belongs to
// the library runner, never to other callers of the shared HTTP client.
func IndexFailure(err error) (code string, after time.Duration, retry bool) {
	var e *indexFailure
	if errors.As(err, &e) {
		return e.code, e.after, e.retry
	}
	return "invalid_data", 0, false
}

func transportFailure(err error, message string) error {
	e := &indexFailure{message: message, code: "transport", retry: true}
	var n net.Error
	switch {
	case errors.Is(err, context.Canceled):
		e.code = "canceled"
		e.retry = false
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &n) && n.Timeout():
		e.code = "timeout"
	case errors.Is(err, io.EOF):
		e.code = "eof"
	case errors.Is(err, io.ErrUnexpectedEOF):
		e.code = "truncated"
	case errors.Is(err, syscall.ECONNRESET):
		e.code = "reset"
	case errors.Is(err, syscall.ECONNREFUSED):
		e.code = "refused"
	case errors.Is(err, syscall.EPIPE):
		e.code = "broken_pipe"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		e.code = "unreachable"
	case n != nil && n.Temporary():
		e.code = "temporary_network"
	default:
		e.code = "invalid_or_permanent"
		e.retry = false
	}
	return e
}

func statusFailure(status int, header string) error {
	e := &indexFailure{message: fmt.Sprintf("provider returned HTTP %d", status), code: fmt.Sprintf("http_%d", status)}
	switch status {
	case 408, 429, 500, 502, 503, 504:
		e.retry = true
	default:
		return e
	}
	header = strings.TrimSpace(header)
	if at, err := http.ParseTime(header); err == nil {
		e.after = max(0, time.Until(at))
	} else if header != "" && strings.Trim(header, "0123456789") == "" {
		seconds, err := strconv.ParseUint(header, 10, 32)
		if err != nil || seconds > 86400 {
			e.retry = false
		} else {
			e.after = time.Duration(seconds) * time.Second
		}
	}
	return e
}
