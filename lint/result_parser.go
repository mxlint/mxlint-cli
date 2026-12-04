package lint

import (
	"fmt"
	"strings"
)

// parseRuleResult validates the standard {allow, errors} return shape from Rego/JS/TS rules.
func parseRuleResult(rs map[string]interface{}) (allow bool, errors []string, err error) {
	if rs == nil {
		return false, nil, fmt.Errorf("rule returned nil result")
	}

	allowVal, ok := rs["allow"]
	if !ok {
		return false, nil, fmt.Errorf("rule result missing required field \"allow\"")
	}
	allow, ok = allowVal.(bool)
	if !ok {
		return false, nil, fmt.Errorf("rule result field \"allow\" must be a boolean, got %T", allowVal)
	}

	errorsVal, hasErrors := rs["errors"]
	if !hasErrors || errorsVal == nil {
		return allow, []string{}, nil
	}

	switch e := errorsVal.(type) {
	case []interface{}:
		out := make([]string, 0, len(e))
		for _, item := range e {
			out = append(out, fmt.Sprintf("%v", item))
		}
		return allow, out, nil
	case []string:
		return allow, append([]string{}, e...), nil
	default:
		return false, nil, fmt.Errorf("rule result field \"errors\" must be an array, got %T", errorsVal)
	}
}

func failureFromRuleResult(allow bool, errors []string) *Failure {
	if allow {
		return nil
	}
	message := strings.Join(errors, "\n")
	if message == "" {
		message = "Rule returned allow=false with no error messages"
	}
	return &Failure{
		Message: message,
		Type:    FailureTypeAssertion,
	}
}

func runtimeFailure(message string) *Failure {
	return &Failure{
		Message: message,
		Type:    FailureTypeRuntime,
	}
}

func runtimeTestcase(name string, durationSeconds float64, message string) *Testcase {
	return &Testcase{
		Name:    name,
		Time:    durationSeconds,
		Failure: runtimeFailure(message),
	}
}

func newDiagnostic(severity, code, message, rulePath, file string) Diagnostic {
	return Diagnostic{
		Severity: severity,
		Code:     code,
		Message:  message,
		RulePath: rulePath,
		File:     file,
	}
}
