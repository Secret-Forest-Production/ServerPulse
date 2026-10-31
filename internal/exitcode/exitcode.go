// Package exitcode carries the process exit codes defined in PRD §4.D.
package exitcode

import "errors"

const (
	OK          = 0
	General     = 1
	Usage       = 2 // bad usage, invalid config, confirmation refused
	Auth        = 3
	Unreachable = 4
	NotFound    = 5
	Denied      = 6
	Storage     = 7
)

// Error attaches an exit code to an error.
type Error struct {
	Code int
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

func Wrap(code int, err error) error {
	if err == nil {
		return nil
	}
	return &Error{Code: code, Err: err}
}

// Of returns the exit code for err (General when none is attached).
func Of(err error) int {
	if err == nil {
		return OK
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return General
}
