// Package hostapi contains the Host API contracts and the core bridge that
// mediates every plugin access to storage, jobs, events, logs, HTTP and OS
// capabilities.
package hostapi

import (
	"context"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// RequestContext is injected by the core and cannot be forged by plugins.
type RequestContext struct {
	PluginID  string
	PluginVer string
	// FileRootsPluginID optionally overrides the plugin whose filesystem roots
	// apply to this invocation. Provider calls keep the consumer plugin id here.
	FileRootsPluginID string
	UserID            string
	Role              string
	RequestID         string
	Capabilities      map[string]bool
	ApprovedCaps      map[string]bool
}

// Bridge is the narrow contract implemented by the core's host API bridge.
type Bridge interface {
	InvokeCore(ctx context.Context, capability, operation string, args map[string]any) (any, *errs.Error)
	StorageGet(ctx context.Context, namespace, key string) (any, *errs.Error)
	StoragePut(ctx context.Context, namespace, key string, value any) *errs.Error
	StorageDelete(ctx context.Context, namespace, key string) *errs.Error
	JobsEnqueue(ctx context.Context, handler string, args map[string]any, schedule string) (string, *errs.Error)
	EventsPublish(ctx context.Context, topic string, payload any) *errs.Error
	LogsWrite(ctx context.Context, level, message string, fields map[string]any) *errs.Error
	HTTPRequest(ctx context.Context, profile string, request HTTPRequest) (*HTTPResponse, *errs.Error)
}

// HTTPRequest is the constrained outbound HTTP profile exposed to plugins.
type HTTPRequest struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      []byte            `json:"body,omitempty"`
	MaxBytes  int64             `json:"max_bytes,omitempty"`
	TimeoutMS int               `json:"timeout_ms,omitempty"`
}

// HTTPResponse is streamed into a bounded buffer and returned as bytes.
type HTTPResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    []byte            `json:"body,omitempty"`
	Elapsed time.Duration     `json:"elapsed_ns"`
}
