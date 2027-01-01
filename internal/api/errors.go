package api

import (
	"encoding/json"
	"net/http"

	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

// Error codes aligned with the API documentation.
const (
	CodeValidationError       = "VALIDATION_ERROR"
	CodeUnauthorized          = "UNAUTHORIZED"
	CodeForbidden             = "FORBIDDEN"
	CodeEnvironmentNotFound   = "ENVIRONMENT_NOT_FOUND"
	CodeStateConflict         = "STATE_CONFLICT"
	CodeQuotaExceeded         = "QUOTA_EXCEEDED"
	CodeIdempotencyKeyReused  = "IDEMPOTENCY_KEY_REUSED"
	CodeSpecVersionConflict   = "SPEC_VERSION_CONFLICT"
	CodeCapabilityUnsupported = "CAPABILITY_UNSUPPORTED"
	CodeRateLimited           = "RATE_LIMITED"
	CodeCapacityUnavailable   = "CAPACITY_UNAVAILABLE"
	CodeRuntimeUnavailable    = "RUNTIME_UNAVAILABLE"
	CodeOperationNotFound     = "OPERATION_NOT_FOUND"
)

// ErrorResponse is the top-level error envelope returned by all API failures.
type ErrorResponse struct {
	Error     model.APIError `json:"error"`
	RequestID string         `json:"requestId"`
}

// writeError sends a standard error response built from the provided fields.
func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string, retryable bool) {
	apiErr := model.APIError{
		Code:      code,
		Message:   message,
		Retryable: retryable,
	}
	writeAPIError(w, r, status, apiErr)
}

// writeAPIError sends a standard error response from a fully formed APIError.
func writeAPIError(w http.ResponseWriter, r *http.Request, status int, apiErr model.APIError) {
	resp := ErrorResponse{
		Error:     apiErr,
		RequestID: requestIDFromContext(r.Context()),
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}
