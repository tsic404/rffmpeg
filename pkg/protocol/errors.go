package protocol

import (
	"errors"
	"fmt"
)

var (
	ErrInvalidRequest    = errors.New("invalid request")
	ErrUnauthorized      = errors.New("unauthorized")
	ErrNotFound          = errors.New("resource not found")
	ErrConflict          = errors.New("resource conflict")
	ErrInternalError     = errors.New("internal server error")
	ErrWorkerUnavailable = errors.New("no worker available")
	ErrJobFailed         = errors.New("job failed")
	ErrUploadFailed      = errors.New("upload failed")
	ErrDownloadFailed    = errors.New("download failed")
	ErrInvalidJobStatus  = errors.New("invalid job status")
	ErrInvalidFileID     = errors.New("invalid file id")
	ErrWorkerNotFound    = errors.New("worker not found")

	// ErrJobNotOwned is returned when a worker reports a terminal state for a job
	// it no longer owns (reassigned to another worker after failover, or already
	// in a terminal state). The stale report must not overwrite the current owner's
	// result.
	ErrJobNotOwned = errors.New("job no longer assigned to this worker")
	ErrJobNotFound = errors.New("job not found")
	ErrJobTerminal = errors.New("job already in terminal state")
	// ErrWorkerAtCapacity is returned when a job's conditional assignment
	// finds the target worker already running or queued with its maximum
	// number of concurrent jobs. The job stays pending for another attempt.
	ErrWorkerAtCapacity  = errors.New("worker at concurrent job capacity")
	ErrRateLimitExceeded = errors.New("rate limit exceeded")

	// ErrMigrationEventNotFound is returned when a migration event ID is not
	// present in the audit log (migration_events table).
	ErrMigrationEventNotFound = errors.New("migration event not found")
)

type ProtocolError struct {
	Code    ErrorCode
	Message string
	Detail  string
	Err     error
}

func (e *ProtocolError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Code, e.Message, e.Detail)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *ProtocolError) Unwrap() error {
	return e.Err
}

func NewProtocolError(code ErrorCode, message string, err error) *ProtocolError {
	return &ProtocolError{
		Code:    code,
		Message: message,
		Err:     err,
	}
}

func NewProtocolErrorWithDetail(code ErrorCode, message, detail string, err error) *ProtocolError {
	return &ProtocolError{
		Code:    code,
		Message: message,
		Detail:  detail,
		Err:     err,
	}
}

func (e *ProtocolError) ToResponse() ErrorResponse {
	return ErrorResponse{
		Code:    e.Code,
		Message: e.Message,
		Detail:  e.Detail,
	}
}
