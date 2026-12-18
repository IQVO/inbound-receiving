package http

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// FuzzDecodeOptionalJSONAcceptsOnlyOneJSONValue: any request body either decodes or is rejected; an accepted
// body is exactly one JSON value (trailing data, including a stray closing bracket, is never accepted).
func FuzzDecodeOptionalJSONAcceptsOnlyOneJSONValue(f *testing.F) {
	for _, s := range []string{`{}`, `{"a":1}`, `{} {}`, `{}}`, `{}]`, `[1]`, `null`, `{"a":`, ``} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		var dst map[string]any
		if err := decodeOptionalJSON(httptest.NewRequest("POST", "/", bytes.NewReader(body)), &dst); err != nil {
			return
		}
		if !json.Valid(body) && len(bytes.TrimSpace(body)) != 0 {
			t.Fatalf("decodeOptionalJSON accepted invalid JSON %q", body)
		}
	})
}
