// Package errdesc describes an error for a log line or a span without the
// values it quotes: PostgreSQL, JSON and time parse errors repeat request and
// event content, which must not leave this service through telemetry.
package errdesc

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// sqlStater is what a PostgreSQL driver error offers (pgconn.PgError), so this
// package needs no driver import.
type sqlStater interface{ SQLState() string }

var lineBreaks = strings.NewReplacer("\r", "", "\n", "")

// Of returns a value-free text of err ("" for nil): the SQLSTATE of a
// PostgreSQL error, the field of a JSON error, and otherwise the error text
// without line breaks.
func Of(err error) string {
	if err == nil {
		return ""
	}
	var (
		pg     sqlStater
		kind   *json.UnmarshalTypeError
		syntax *json.SyntaxError
		when   *time.ParseError
	)
	switch {
	case errors.As(err, &pg):
		return "postgres error, SQLSTATE " + lineBreaks.Replace(pg.SQLState())
	case errors.As(err, &kind):
		return "json: field " + lineBreaks.Replace(kind.Field) + " has the wrong JSON kind"
	case errors.As(err, &syntax):
		return "json: syntax error"
	case errors.As(err, &when):
		return "invalid time value"
	}
	return lineBreaks.Replace(err.Error())
}
