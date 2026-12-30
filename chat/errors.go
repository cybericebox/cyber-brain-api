package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Code is the stable code of a failure.
type Code string

// The codes of the error answers.
const (
	CodeBadRequest        Code = "bad_request"
	CodeUnauthenticated   Code = "unauthenticated"
	CodeForbidden         Code = "forbidden"
	CodeNotFound          Code = "not_found"
	CodeAsleep            Code = "chat_asleep"
	CodeNotUp             Code = "not_up"     // a run that has not come up yet, or is over
	CodeNoNetwork         Code = "no_network" // the network of a task does not answer, or runs here join none
	CodeNotReady          Code = "not_ready"
	CodeBusy              Code = "busy"
	CodeConflict          Code = "conflict"
	CodeGone              Code = "gone"
	CodeTooLarge          Code = "too_large"
	CodeUnsupportedFormat Code = "unsupported_format"
	CodeDigestMismatch    Code = "digest_mismatch"
	CodeRateLimited       Code = "rate_limited"
	CodeInternal          Code = "internal"
	CodeUnavailable       Code = "unavailable"
)

// The failures a caller tells apart with errors.Is. An *Error of the matching code is one of them.
var (
	ErrBadRequest      = errors.New("cyber-brain: bad request")
	ErrUnauthenticated = errors.New("cyber-brain: the client certificate or token is refused")
	ErrForbidden       = errors.New("cyber-brain: forbidden")
	ErrNotFound        = errors.New("cyber-brain: not found")
	// ErrAsleep: the chat does not answer now. Wake it; ErrNotFound from that means there is no chat. A run that does not
	// answer is not up yet, or it is over.
	ErrAsleep = errors.New("cyber-brain: the chat does not answer now")
	// ErrNoNetwork: a run could not join the network of its task.
	ErrNoNetwork         = errors.New("cyber-brain: no connection to the network of the task")
	ErrNotReady          = errors.New("cyber-brain: the chat is not ready for this")
	ErrBusy              = errors.New("cyber-brain: the chat is replying or building")
	ErrConflict          = errors.New("cyber-brain: conflict")
	ErrGone              = errors.New("cyber-brain: gone")
	ErrTooLarge          = errors.New("cyber-brain: above a limit")
	ErrUnsupportedFormat = errors.New("cyber-brain: unsupported archive format")
	ErrDigestMismatch    = errors.New("cyber-brain: the archive does not match its digest")
	ErrRateLimited       = errors.New("cyber-brain: rate limited")
	ErrInternal          = errors.New("cyber-brain: internal failure")
	ErrUnavailable       = errors.New("cyber-brain: unavailable")
	// ErrUnreachable is a failure to talk to the server at all.
	ErrUnreachable = errors.New("cyber-brain: unreachable")
)

var sentinels = map[Code]error{
	CodeBadRequest: ErrBadRequest, CodeUnauthenticated: ErrUnauthenticated, CodeForbidden: ErrForbidden,
	CodeNotFound: ErrNotFound, CodeAsleep: ErrAsleep, CodeNotUp: ErrAsleep, CodeNotReady: ErrNotReady, CodeBusy: ErrBusy, CodeConflict: ErrConflict,
	CodeGone: ErrGone, CodeTooLarge: ErrTooLarge, CodeUnsupportedFormat: ErrUnsupportedFormat,
	CodeDigestMismatch: ErrDigestMismatch, CodeRateLimited: ErrRateLimited, CodeInternal: ErrInternal,
	CodeUnavailable: ErrUnavailable, CodeNoNetwork: ErrNoNetwork,
}

// codeOfStatus gives a code to an answer without a readable envelope (a proxy in between).
var codeOfStatus = map[int]Code{
	http.StatusBadRequest: CodeBadRequest, http.StatusUnauthorized: CodeUnauthenticated, http.StatusForbidden: CodeForbidden,
	http.StatusNotFound: CodeNotFound, http.StatusConflict: CodeConflict, http.StatusGone: CodeGone,
	http.StatusRequestEntityTooLarge: CodeTooLarge, http.StatusUnsupportedMediaType: CodeUnsupportedFormat,
	http.StatusTooManyRequests: CodeRateLimited, http.StatusInternalServerError: CodeInternal,
	http.StatusBadGateway: CodeUnavailable, http.StatusServiceUnavailable: CodeUnavailable,
	http.StatusGatewayTimeout: CodeUnavailable,
}

// Error is an error answer of the chat API.
type Error struct {
	Status  int            `json:"-"`
	Code    Code           `json:"error"`
	Message string         `json:"message,omitempty"`
	Context map[string]any `json:"context,omitempty"`
	// RetryAfter is what the Retry-After header asked for.
	RetryAfter time.Duration `json:"-"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("cyber-brain answered %d %s: %s", e.Status, e.Code, e.Message)
}

// Is matches the sentinel of the code.
func (e *Error) Is(target error) bool {
	sentinel, ok := sentinels[e.Code]
	return ok && sentinel == target
}

const maxErrorBytes = 64 << 10

// ReadError makes the Error of a response that is not a success. It reads the body and does not close it.
func ReadError(resp *http.Response) *Error {
	e := &Error{}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	if json.Unmarshal(body, e) != nil || e.Code == "" {
		*e = Error{Code: codeOfStatus[resp.StatusCode]}
	}
	e.Status = resp.StatusCode
	if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
		e.RetryAfter = time.Duration(seconds) * time.Second
	}
	return e
}

// WriteError answers a request with e. It is for servers.
func WriteError(w http.ResponseWriter, e Error) {
	w.Header().Set("Content-Type", "application/json")
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(e.RetryAfter/time.Second)))
	}
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(e)
}
