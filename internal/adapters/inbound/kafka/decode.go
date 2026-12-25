package kafka

import (
	"context"
	"encoding/json"
	"errors"

	ce "github.com/cloudevents/sdk-go/v2/event"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/claudioed/inbound-receiving/internal/application/errdesc"
)

// The fixed reasons logged and spanned in place of error texts that quote the
// payload.
const (
	reasonNotCloudEvent = "not a valid CloudEvents 1.0 event"
	reasonInvalidEvent  = "the event failed validation"
)

// decodeError is a payload decode failure described without payload values.
type decodeError struct{ reason string }

func (e *decodeError) Error() string { return e.reason }

// decodeData is e.DataAs with a value-free error: the SDK's own error quotes
// the whole payload, so it is rebuilt from a second decode of the data.
func decodeData(e ce.Event, dst any) error {
	if e.DataAs(dst) == nil {
		return nil
	}
	var (
		kind   *json.UnmarshalTypeError
		syntax *json.SyntaxError
	)
	err := json.Unmarshal(e.Data(), dst)
	if errors.As(err, &kind) || errors.As(err, &syntax) {
		return &decodeError{reason: errdesc.Of(err)}
	}
	return &decodeError{reason: "the payload has an invalid value"}
}

// markFailed marks the consume span of ctx failed for a message that is
// skipped or dead-lettered rather than retried. reason is value-free.
func markFailed(ctx context.Context, reason string) {
	trace.SpanFromContext(ctx).SetStatus(codes.Error, reason)
}
