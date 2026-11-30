package protocol

import "errors"

type InferenceFailure struct {
	Code    string
	Message string
}

func (e *InferenceFailure) Error() string { return e.Message }

var (
	ErrInferenceCapacity = &InferenceFailure{"inference_capacity", "All inference slots and the waiting queue are occupied."}
	ErrGuestLost         = &InferenceFailure{"guest_lost", "The loaded model lost an RPC Guest connection."}
	ErrNativeStalled     = &InferenceFailure{"native_stalled", "An RPC operation stopped receiving its expected reply."}
	ErrRuntimeUnhealthy  = &InferenceFailure{"runtime_unhealthy", "The native runtime is unavailable and requires recovery."}
)

// InferenceError exposes only stable codes and client-safe messages for known failures.
func InferenceError(err error) (code, message string) {
	var failure *InferenceFailure
	if errors.As(err, &failure) {
		return failure.Code, failure.Message
	}
	return "inference_error", err.Error()
}
