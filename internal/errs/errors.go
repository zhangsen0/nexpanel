// Package errs defines stable API error codes shared by the core, plugin
// runtime, host API bridge, marketplace and OS adapters.
package errs

import "fmt"

// Stable error codes. The HTTP layer maps these to status codes.
const (
	AuthRequired           = "AUTH_REQUIRED"
	AuthInvalid            = "AUTH_INVALID"
	AuthRateLimited        = "AUTH_RATE_LIMITED"
	CSRFInvalid            = "CSRF_INVALID"
	PermissionDenied       = "PERMISSION_DENIED"
	CapabilityDenied       = "CAPABILITY_DENIED"
	Unsupported            = "UNSUPPORTED"
	InvalidArgument        = "INVALID_ARGUMENT"
	NotFound               = "NOT_FOUND"
	Conflict               = "CONFLICT"
	TaskTimeout            = "TASK_TIMEOUT"
	TaskCancelled          = "TASK_CANCELLED"
	PluginInvalid          = "PLUGIN_INVALID"
	PluginSignatureInvalid = "PLUGIN_SIGNATURE_INVALID"
	PluginIncompatible     = "PLUGIN_INCOMPATIBLE"
	DownloadFailed         = "DOWNLOAD_FAILED"
	ChecksumMismatch       = "CHECKSUM_MISMATCH"
	UpdateFailed           = "UPDATE_FAILED"
	RollbackFailed         = "ROLLBACK_FAILED"
	OSOperationFailed      = "OS_OPERATION_FAILED"
	StorageCorrupted       = "STORAGE_CORRUPTED"
	RequestTooLarge        = "REQUEST_TOO_LARGE"
	RateLimited            = "RATE_LIMITED"
	Internal               = "INTERNAL_ERROR"

	// Plugin VM errors.
	PluginFuelExhausted = "PLUGIN_FUEL_EXHAUSTED"
	PluginTimeout       = "PLUGIN_TIMEOUT"
	PluginMemoryLimit   = "PLUGIN_MEMORY_LIMIT"
	PluginStackOverflow = "PLUGIN_STACK_OVERFLOW"
	PluginRuntimeError  = "PLUGIN_RUNTIME_ERROR"
	PluginHostDenied    = "PLUGIN_HOST_DENIED"
)

// Error is the stable error shape returned across module boundaries. It is
// intentionally independent of net/http so every subsystem can use it.
type Error struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Retryable  bool   `json:"retryable"`
	Platform   string `json:"platform,omitempty"`
	NativeCode any    `json:"native_code,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return e.Message
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// New builds a stable error.
func New(code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// Wrap copies an error into the stable shape. Unknown errors become INTERNAL
// with a non-sensitive message.
func Wrap(err error) *Error {
	if err == nil {
		return nil
	}
	if e, ok := err.(*Error); ok {
		return e
	}
	return &Error{Code: Internal, Message: "内部错误"}
}

// WithPlatform attaches platform metadata used by OS adapters.
func (e *Error) WithPlatform(platform string, native any) *Error {
	if e == nil {
		return nil
	}
	e.Platform = platform
	e.NativeCode = native
	return e
}

// Retry marks the error as retryable.
func (e *Error) Retry() *Error {
	if e != nil {
		e.Retryable = true
	}
	return e
}

// Errorf is a convenience helper for invalid argument style errors.
func Invalid(format string, args ...any) *Error {
	return New(InvalidArgument, fmt.Sprintf(format, args...))
}
