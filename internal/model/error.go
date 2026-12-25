package model

// Error is a topology change that was refused. Nothing is applied when it is returned.
//
// Functions of this package return it as *Error; callers match it with errors.As and a target
// of type *Error.
type Error struct {
	// Code is the stable, machine-readable reason, such as BAD_ID or DUPLICATE_ASSET.
	Code string
	// Message says what was wrong, for people.
	Message string
}

// Error returns the message, without the code.
func (e *Error) Error() string {
	return e.Message
}

func newError(code, message string) *Error {
	return &Error{Code: code, Message: message}
}
