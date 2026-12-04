package lint

import "testing"

func TestParseRuleResult(t *testing.T) {
	t.Run("valid allow true", func(t *testing.T) {
		allow, errors, err := parseRuleResult(map[string]interface{}{
			"allow":  true,
			"errors": []interface{}{},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !allow {
			t.Fatal("expected allow=true")
		}
		if len(errors) != 0 {
			t.Fatalf("expected no errors, got %v", errors)
		}
	})

	t.Run("valid allow false with errors", func(t *testing.T) {
		allow, errors, err := parseRuleResult(map[string]interface{}{
			"allow":  false,
			"errors": []interface{}{"bad", "worse"},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if allow {
			t.Fatal("expected allow=false")
		}
		if len(errors) != 2 {
			t.Fatalf("expected 2 errors, got %v", errors)
		}
	})

	t.Run("missing allow", func(t *testing.T) {
		_, _, err := parseRuleResult(map[string]interface{}{"errors": []interface{}{}})
		if err == nil {
			t.Fatal("expected error for missing allow")
		}
	})

	t.Run("non-bool allow", func(t *testing.T) {
		_, _, err := parseRuleResult(map[string]interface{}{"allow": "yes"})
		if err == nil {
			t.Fatal("expected error for non-bool allow")
		}
	})

	t.Run("non-array errors", func(t *testing.T) {
		_, _, err := parseRuleResult(map[string]interface{}{
			"allow":  true,
			"errors": "nope",
		})
		if err == nil {
			t.Fatal("expected error for non-array errors")
		}
	})

	t.Run("nil map", func(t *testing.T) {
		_, _, err := parseRuleResult(nil)
		if err == nil {
			t.Fatal("expected error for nil result")
		}
	})
}
