package lint

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRuleJS(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatalf("failed to write rule: %v", err)
	}
	return path
}

func writeYAML(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatalf("failed to write yaml: %v", err)
	}
	return path
}

func TestEvalDoesNotCrashOnBadJavascriptReturnShape(t *testing.T) {
	tempDir := t.TempDir()
	writeRuleJS(t, tempDir, "bad_shape.js", `
const metadata = {
  title: "Bad Shape",
  description: "Returns wrong shape",
  custom: {
    category: "Test",
    rulename: "BadShape",
    severity: "HIGH",
    rulenumber: "099_0001",
    remediation: "Fix rule",
    input: ".*\\.yaml"
  }
};
function rule(input) {
  return { ok: true };
}
`)
	writeYAML(t, tempDir, "input.yaml", `Name: "Test"`)
	jsonPath := filepath.Join(tempDir, "report.json")

	result, err := EvalAllWithResults(tempDir, tempDir, "", jsonPath, false, false, nil)
	if err == nil {
		t.Fatal("expected lint error for runtime failure")
	}

	suites, ok := result.(TestSuites)
	if !ok {
		t.Fatalf("expected TestSuites, got %T", result)
	}
	if len(suites.Testsuites) != 1 || len(suites.Testsuites[0].Testcases) != 1 {
		t.Fatalf("expected one suite/testcase, got %+v", suites.Testsuites)
	}
	failure := suites.Testsuites[0].Testcases[0].Failure
	if failure == nil || failure.Type != FailureTypeRuntime {
		t.Fatalf("expected RuntimeError failure, got %+v", failure)
	}
	if _, statErr := os.Stat(jsonPath); statErr != nil {
		t.Fatalf("expected JSON report to be written: %v", statErr)
	}
}

func TestEvalDoesNotCrashOnMissingJavascriptRuleFunction(t *testing.T) {
	tempDir := t.TempDir()
	writeRuleJS(t, tempDir, "missing_rule.js", `
const metadata = {
  title: "Missing Rule Fn",
  description: "No rule export",
  custom: {
    category: "Test",
    rulename: "MissingRule",
    severity: "HIGH",
    rulenumber: "099_0002",
    remediation: "Add rule()",
    input: ".*\\.yaml"
  }
};
`)
	writeYAML(t, tempDir, "input.yaml", `Name: "Test"`)

	result, err := EvalAllWithResults(tempDir, tempDir, "", "", false, false, nil)
	if err == nil {
		t.Fatal("expected lint error")
	}
	suites := result.(TestSuites)
	failure := suites.Testsuites[0].Testcases[0].Failure
	if failure == nil || failure.Type != FailureTypeRuntime {
		t.Fatalf("expected RuntimeError, got %+v", failure)
	}
	if !strings.Contains(failure.Message, "rule(...) function not found") {
		t.Fatalf("unexpected message: %s", failure.Message)
	}
}

func TestEvalDoesNotCrashOnBadTypescriptReturnShape(t *testing.T) {
	tempDir := t.TempDir()
	tsPath := filepath.Join(tempDir, "bad_shape.ts")
	if err := os.WriteFile(tsPath, []byte(`
const metadata = {
  title: "Bad TS Shape",
  description: "Returns wrong shape",
  custom: {
    category: "Test",
    rulename: "BadTSShape",
    severity: "HIGH",
    rulenumber: "099_0003",
    remediation: "Fix rule",
    input: ".*\\.yaml"
  }
};
function rule(input: any) {
  return "nope";
}
`), 0644); err != nil {
		t.Fatalf("failed to write ts rule: %v", err)
	}
	writeYAML(t, tempDir, "input.yaml", `Name: "Test"`)

	result, err := EvalAllWithResults(tempDir, tempDir, "", "", false, false, nil)
	if err == nil {
		t.Fatal("expected lint error")
	}
	suites := result.(TestSuites)
	failure := suites.Testsuites[0].Testcases[0].Failure
	if failure == nil || failure.Type != FailureTypeRuntime {
		t.Fatalf("expected RuntimeError, got %+v", failure)
	}
}

func TestEvalContinuesWhenOneRuleIsBroken(t *testing.T) {
	tempDir := t.TempDir()
	writeRuleJS(t, tempDir, "broken.js", `function rule(input) { return { allow: true, errors: [] }; }`)
	writeRuleJS(t, tempDir, "good.js", `
const metadata = {
  title: "Good Rule",
  description: "Always passes",
  custom: {
    category: "Test",
    rulename: "GoodRule",
    severity: "LOW",
    rulenumber: "099_0004",
    remediation: "N/A",
    input: ".*\\.yaml"
  }
};
function rule(input) {
  return { allow: true, errors: [] };
}
`)
	writeYAML(t, tempDir, "input.yaml", `Name: "Test"`)
	jsonPath := filepath.Join(tempDir, "report.json")

	result, err := EvalAllWithResults(tempDir, tempDir, "", jsonPath, false, false, nil)
	if err != nil {
		// RULE_LOAD diagnostics cause exit error by design.
		if !strings.Contains(err.Error(), "failures") {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	suites := result.(TestSuites)
	if len(suites.Rules) != 1 {
		t.Fatalf("expected 1 loaded rule, got %d", len(suites.Rules))
	}
	if len(suites.Diagnostics) == 0 {
		t.Fatal("expected RULE_LOAD diagnostic for broken rule")
	}

	raw, readErr := os.ReadFile(jsonPath)
	if readErr != nil {
		t.Fatalf("expected JSON report: %v", readErr)
	}
	var parsed TestSuites
	if unmarshalErr := json.Unmarshal(raw, &parsed); unmarshalErr != nil {
		t.Fatalf("invalid JSON report: %v", unmarshalErr)
	}
	if len(parsed.Diagnostics) == 0 {
		t.Fatal("expected diagnostics in JSON report")
	}
}

func TestEvalInvalidPatternBecomesRuntimeFailureNotAbort(t *testing.T) {
	tempDir := t.TempDir()
	writeRuleJS(t, tempDir, "bad_pattern.js", `
const metadata = {
  title: "Bad Pattern",
  description: "Invalid regex",
  custom: {
    category: "Test",
    rulename: "BadPattern",
    severity: "HIGH",
    rulenumber: "099_0005",
    remediation: "Fix pattern",
    input: "("
  }
};
function rule(input) {
  return { allow: true, errors: [] };
}
`)
	writeRuleJS(t, tempDir, "good.js", `
const metadata = {
  title: "Good Rule",
  description: "Always passes",
  custom: {
    category: "Test",
    rulename: "GoodRule",
    severity: "LOW",
    rulenumber: "099_0006",
    remediation: "N/A",
    input: ".*\\.yaml"
  }
};
function rule(input) {
  return { allow: true, errors: [] };
}
`)
	writeYAML(t, tempDir, "input.yaml", `Name: "Test"`)

	result, err := EvalAllWithResults(tempDir, tempDir, "", "", false, false, nil)
	if err == nil {
		t.Fatal("expected failures from invalid pattern rule")
	}
	suites := result.(TestSuites)
	if len(suites.Testsuites) != 2 {
		t.Fatalf("expected both rules evaluated, got %d suites", len(suites.Testsuites))
	}

	var sawRuntime bool
	var sawPass bool
	for _, suite := range suites.Testsuites {
		if suite.Failures > 0 && len(suite.Testcases) > 0 && suite.Testcases[0].Failure != nil && suite.Testcases[0].Failure.Type == FailureTypeRuntime {
			sawRuntime = true
		}
		if suite.Failures == 0 && suite.Tests > 0 {
			sawPass = true
		}
	}
	if !sawRuntime {
		t.Fatal("expected runtime failure for invalid pattern")
	}
	if !sawPass {
		t.Fatal("expected good rule to still pass")
	}
}

func TestEvalDoesNotCrashOnBadRegoReturnShape(t *testing.T) {
	tempDir := t.TempDir()
	regoPath := filepath.Join(tempDir, "bad_shape.rego")
	if err := os.WriteFile(regoPath, []byte(`# METADATA
# title: Bad Rego Shape
# description: Returns unexpected package document
# custom:
#  category: Test
#  rulename: BadRegoShape
#  severity: HIGH
#  rulenumber: 099_0007
#  remediation: Fix rule
#  input: .*\.yaml
package app.test.bad_shape
import rego.v1

result := "not-an-object"
`), 0644); err != nil {
		t.Fatalf("failed to write rego: %v", err)
	}
	writeYAML(t, tempDir, "input.yaml", `Name: "Test"`)

	result, err := EvalAllWithResults(tempDir, tempDir, "", "", false, false, nil)
	if err == nil {
		t.Fatal("expected lint error for bad rego shape")
	}
	suites := result.(TestSuites)
	if len(suites.Testsuites) == 0 || len(suites.Testsuites[0].Testcases) == 0 {
		t.Fatalf("expected testcase result, got %+v", suites)
	}
	failure := suites.Testsuites[0].Testcases[0].Failure
	if failure == nil || failure.Type != FailureTypeRuntime {
		t.Fatalf("expected RuntimeError failure, got %+v", failure)
	}
}
