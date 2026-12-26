package pgtrace

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestRedactKeepsTheClassAndDropsTheText(t *testing.T) {
	const secret = "quoted-row-value"
	pg := &pgconn.PgError{Severity: "ERROR", Code: "22P02", Message: secret, Detail: secret}
	for _, cause := range []error{pg, errors.New("failed to encode " + secret), pgx.ErrNoRows, context.Canceled} {
		if got := redact(cause); strings.Contains(got.Error(), secret) {
			t.Errorf("redact(%T) = %q, carries the value", cause, got)
		}
	}
	var got *pgconn.PgError
	if !errors.As(redact(pg), &got) || got.Code != "22P02" || got.Detail != "" {
		t.Errorf("redact lost the SQLSTATE or kept the detail: %+v", got)
	}
	if !errors.Is(redact(pgx.ErrNoRows), pgx.ErrNoRows) || redact(nil) != nil {
		t.Error("no-rows and nil must pass through")
	}
}
