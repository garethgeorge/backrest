package restic

import "testing"

type jsonTestStruct struct {
	Value int `json:"value"`
}

func TestParseJSONSkippingWarnings_NoWarnings(t *testing.T) {
	var result jsonTestStruct
	parsed, skipped, err := ParseJSONSkippingWarnings([]byte("{\"value\":1}"), &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(skipped) != 0 {
		t.Fatalf("expected no skipped warnings, got %q", string(skipped))
	}
	if string(parsed) != "{\"value\":1}" {
		t.Fatalf("unexpected parsed output: %q", string(parsed))
	}
	if result.Value != 1 {
		t.Fatalf("unexpected parsed value: %d", result.Value)
	}
}

func TestParseJSONSkippingWarnings_WithWarnings(t *testing.T) {
	var result jsonTestStruct
	input := []byte("warning: foo\n{\"value\":2}\n")
	parsed, skipped, err := ParseJSONSkippingWarnings(input, &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(skipped) != "warning: foo" {
		t.Fatalf("expected skipped warning %q, got %q", "warning: foo", string(skipped))
	}
	if string(parsed) != "{\"value\":2}" {
		t.Fatalf("unexpected parsed output: %q", string(parsed))
	}
	if result.Value != 2 {
		t.Fatalf("unexpected parsed value: %d", result.Value)
	}
}

func TestParseJSONSkippingWarnings_NoNewline(t *testing.T) {
	var result jsonTestStruct
	input := []byte("warning without newline {\"value\":3}")
	if _, _, err := ParseJSONSkippingWarnings(input, &result); err == nil {
		t.Fatalf("expected error when JSON cannot be located")
	}
}
