package errdesc_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/claudioed/inbound-receiving/internal/application/errdesc"
)

func TestOfDropsQuotedValues(t *testing.T) {
	var at struct {
		At time.Time `json:"at"`
	}
	var n struct {
		N int `json:"n"`
	}
	for want, err := range map[string]error{
		"":                                      nil,
		"postgres error, SQLSTATE 22P02":        fmt.Errorf("save: %w", &pgconn.PgError{Code: "22P02", Message: `bad "secret"`}),
		"invalid time value":                    json.Unmarshal([]byte(`{"at":"secret"}`), &at),
		"json: field n has the wrong JSON kind": json.Unmarshal([]byte(`{"n":"secret"}`), &n),
		"json: syntax error":                    json.Unmarshal([]byte(`{`), &n),
		"ab":                                    errors.New("a\r\nb"),
	} {
		if got := errdesc.Of(err); got != want {
			t.Errorf("Of(%v) = %q, want %q", err, got, want)
		}
	}
}
