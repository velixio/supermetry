// Package shownerror is the text that people see instead of an error whose cause
// lies in the server itself, such as one of the database or of a stored file.
package shownerror

import (
	"context"
	"log/slog"
)

// Text says where the cause is.
const Text = "an internal error; the server log has the details"

// Internal logs cause under message and returns Text.
func Internal(ctx context.Context, message string, cause error, attrs ...any) string {
	slog.ErrorContext(ctx, message, append(attrs, "error", cause)...)
	return Text
}
