package analyticsstore

import (
	"fmt"
	"strings"
	"testing"
)

type leakyCauseError struct{}

func (leakyCauseError) Error() string    { return "duplicate key value (name)=(secret-value)" }
func (leakyCauseError) SQLState() string { return "23505" }

// sanitizeErr is what this package's background log lines record.
func TestSanitizeErr_DropsStoredValues(t *testing.T) {
	got := sanitizeErr(fmt.Errorf("pass: %w", leakyCauseError{}))
	if !strings.Contains(got, "23505") || strings.Contains(got, "secret-value") {
		t.Fatalf("want the SQLSTATE and no stored value, got %q", got)
	}
}
