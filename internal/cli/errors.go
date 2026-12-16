package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/stubbedev/laraveld/internal/devconfig"
)

const (
	exitOK          = 0
	exitFailure     = 1
	exitUsage       = 2
	exitNotFound    = 4
	exitTimeout     = 5
	exitInterrupted = 130
)

// Advice is what an error suggests to the person who ran the command: what
// they may have meant, and what to do about it.
type Advice struct {
	Alternatives []string
	Hints        []string
}

func (a Advice) advice() Advice { return a }

// UsageError is a command line the command cannot run.
type UsageError struct {
	Advice

	Err error
}

func (e *UsageError) Error() string { return e.Err.Error() }
func (e *UsageError) Unwrap() error { return e.Err }

// NotFoundError is a missing thing the command was pointed at: no Laravel
// app, an unknown process or group name.
type NotFoundError struct {
	Advice

	Err error
}

func (e *NotFoundError) Error() string { return e.Err.Error() }
func (e *NotFoundError) Unwrap() error { return e.Err }

// TimeoutError is an operation that did not finish in the time it was given.
type TimeoutError struct {
	Advice

	Err error
}

func (e *TimeoutError) Error() string { return e.Err.Error() }
func (e *TimeoutError) Unwrap() error { return e.Err }

// ConflictError is something another process holds that the command needs:
// the app's stack, a port.
type ConflictError struct {
	Advice

	Err error
}

func (e *ConflictError) Error() string { return e.Err.Error() }
func (e *ConflictError) Unwrap() error { return e.Err }

func flagError(cmd *cobra.Command, err error, pointers map[string]string) error {
	var invalidSetting *devconfig.Error
	if !errors.As(err, &invalidSetting) || invalidSetting.File != "" {
		return err
	}

	flag, ok := pointers[invalidSetting.Pointer]
	if !ok {
		return err
	}

	return usageError(cmd, fmt.Errorf("--%s: %w", flag, invalidSetting.Err))
}

func invalid(err error) *UsageError {
	return &UsageError{Advice: noAdvice(), Err: err}
}

func notFound(err error) *NotFoundError {
	return &NotFoundError{Advice: noAdvice(), Err: err}
}

func noAdvice() Advice {
	return Advice{Alternatives: nil, Hints: nil}
}

type outcome struct {
	code string
	exit int
}

func classify(err error) outcome {
	var (
		usage    *UsageError
		config   *devconfig.Error
		notFound *NotFoundError
		timeout  *TimeoutError
		conflict *ConflictError
	)

	switch {
	case errors.As(err, &usage):
		return outcome{code: "usage", exit: exitUsage}
	case errors.As(err, &config):
		return outcome{code: "invalid_config", exit: exitUsage}
	case errors.As(err, &notFound):
		return outcome{code: "not_found", exit: exitNotFound}
	case errors.As(err, &timeout), errors.Is(err, context.DeadlineExceeded):
		return outcome{code: "timeout", exit: exitTimeout}
	case errors.As(err, &conflict):
		return outcome{code: "conflict", exit: exitFailure}
	case errors.Is(err, context.Canceled):
		return outcome{code: "interrupted", exit: exitInterrupted}
	default:
		return outcome{code: "failed", exit: exitFailure}
	}
}

func adviceOf(err error) Advice {
	var advised interface{ advice() Advice }
	if errors.As(err, &advised) {
		return advised.advice()
	}

	return noAdvice()
}
