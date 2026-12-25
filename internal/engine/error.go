package engine

import (
	"fmt"

	"github.com/snclabs/plant-flow/internal/wal"
)

// Error is a request the database refused, with a stable code for clients.
//
// Functions of this package return it as *Error; callers match it with errors.As and a target
// of type *Error.
type Error struct {
	// Status is the HTTP status that fits this refusal.
	Status int
	// Code is the stable, machine-readable reason, such as BAD_EVENT or VERSION_NOT_RETAINED.
	Code string
	// Message says what was wrong, for people.
	Message string
}

// Error returns the message, without the code.
func (e *Error) Error() string {
	return e.Message
}

// NewError returns a refusal with the given HTTP status, code and message.
func NewError(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// BadRequest returns a refusal with status 400.
func BadRequest(code, message string) *Error {
	return NewError(400, code, message)
}

// NotFound returns a refusal with status 404.
func NotFound(code, message string) *Error {
	return NewError(404, code, message)
}

// Conflict returns a refusal with status 409.
func Conflict(code, message string) *Error {
	return NewError(409, code, message)
}

// maxRecord is the largest log record a commit may produce: the log's own limit. A variable
// only so that a test can lower it.
var maxRecord int64 = wal.MaxRecord

// fitsOneRecord refuses a commit whose log record would be larger than the log takes. Nothing
// has been changed at that point; the caller can send the same change in several batches.
func fitsOneRecord(body []byte, what, parts string) error {
	if int64(len(body))+1 > maxRecord {
		return NewError(413, "TOO_LARGE", fmt.Sprintf("this %s needs %d bytes in the log, more than the %d bytes one commit may hold; send its %s in several batches", what, len(body)+1, maxRecord, parts))
	}
	return nil
}
