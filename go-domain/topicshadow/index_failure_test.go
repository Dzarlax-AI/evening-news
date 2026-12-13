package topicshadow

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestIndexFailureClassification(t *testing.T) {
	for _, tt := range []struct {
		err   error
		code  string
		retry bool
	}{
		{io.EOF, "eof", true}, {io.ErrUnexpectedEOF, "truncated", true},
		{syscall.ECONNRESET, "reset", true}, {syscall.EPIPE, "broken_pipe", true},
		{context.DeadlineExceeded, "timeout", true}, {context.Canceled, "canceled", false},
		{errors.New("invalid secret response"), "invalid_or_permanent", false},
	} {
		failure := transportFailure(&url.Error{Op: "GET", URL: "https://secret.invalid", Err: tt.err}, "provider request failed")
		code, _, retry := IndexFailure(failure)
		if code != tt.code || retry != tt.retry || strings.Contains(failure.Error(), "secret") {
			t.Fatal("unsafe failure classification", code)
		}
	}
	for _, n := range []int{408, 429, 500, 502, 503, 504} {
		_, after, retry := IndexFailure(statusFailure(n, "7"))
		if !retry || after != 7*time.Second {
			t.Error("wrong delay", n)
		}
	}
	for _, n := range []int{400, 401, 403, 404, 409, 422, 501} {
		if _, _, retry := IndexFailure(statusFailure(n, "1")); retry {
			t.Error("permanent response retried", n)
		}
	}
}
