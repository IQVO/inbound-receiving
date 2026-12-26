package a2a

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// leakyError stands for a Postgres error: its text quotes a stored value.
type leakyError struct{}

func (leakyError) Error() string    { return "duplicate key value (name)=(secret-value)" }
func (leakyError) SQLState() string { return "23505" }

func leaky() error { return fmt.Errorf("save: %w", leakyError{}) }

// captureLogs routes the default logger to a buffer for the rest of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func assertRedacted(t *testing.T, got string) {
	t.Helper()
	if !strings.Contains(got, "23505") || strings.Contains(got, "secret-value") {
		t.Fatalf("want the SQLSTATE and no stored value, got %q", got)
	}
}

func TestRedaction_A2AUnexpectedError(t *testing.T) {
	logs := captureLogs(t)
	err := leaky()
	_ = problemFromUseCase(context.Background(), err, "")
	assertRedacted(t, logs.String())
}
