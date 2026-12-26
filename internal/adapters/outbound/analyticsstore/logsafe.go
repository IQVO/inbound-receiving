package analyticsstore

import (
	"strings"

	"github.com/claudioed/inbound-receiving/internal/application/errdesc"
)

// Event-derived values (CloudEvent ids, types, subjects, payload fields, decode
// and use-case errors) are external input: strip CR and LF before they reach a
// log attribute so a crafted event cannot forge a log line.

// sanitizeLog strips CR and LF from s before it is logged.
func sanitizeLog(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", "")
}

// sanitizeErr is the value-free, sanitised text of an error ("" for nil).
func sanitizeErr(err error) string {
	if err == nil {
		return ""
	}
	return sanitizeLog(errdesc.Of(err))
}
