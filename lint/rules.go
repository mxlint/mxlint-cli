package lint

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/grafana/sobek"
	"github.com/open-policy-agent/opa/rego"
	"gopkg.in/yaml.v3"
)

func TestAll(rulesPath string) error {

	allRules, err := ReadRulesMetadata(rulesPath)

	if err != nil {
		return err
	}

	// Check for duplicate rule numbers
	ruleNumberMap := make(map[string][]string)
	for _, rule := range allRules {
		if rule.RuleNumber != "" {
			ruleNumberMap[rule.RuleNumber] = append(ruleNumberMap[rule.RuleNumber], rule.Path)
		}
	}

	// Report duplicates
	hasDuplicates := false
	for ruleNumber, paths := range ruleNumberMap {
		if len(paths) > 1 {
			hasDuplicates = true
			log.Errorf("Duplicate rule number '%s' found in the following rules:", ruleNumber)
			for _, path := range paths {
				log.Errorf("  - %s", path)
			}
		}
	}

	if hasDuplicates {
		return fmt.Errorf("found duplicate rule numbers")
	}

	var failed int
	var firstErr error
	for _, rule := range allRules {
		if err := runTestCases(rule); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d rule test(s) failed: %w", failed, firstErr)
	}
	return nil
}

func runTestCases(rule Rule) error {
	log.Infof(">> %s", rule.Path)
	if rule.Language == LanguageJavascript {
		if err := runJavaScriptTestCases(rule); err != nil {
			log.Errorf("Failed: %v", err)
			return err
		}
		return nil
	}
	if rule.Language == LanguageTypescript {
		if err := runTypescriptTestCases(rule); err != nil {
			log.Errorf("Failed: %v", err)
			return err
		}
		return nil
	}
	if rule.Language == LanguageRego {
		if err := runRegoTestCases(rule); err != nil {
			log.Errorf("Failed: %v", err)
			return err
		}
		return nil
	}

	log.Warnf("Skipped unsupported rule %s.", rule.Path)
	return nil
}

func runJavaScriptTestCases(rule Rule) error {

	ruleContent, err := os.ReadFile(rule.Path)
	if err != nil {
		return err
	}

	testFilePath := strings.Replace(rule.Path, ".js", "_test.yaml", 1)
	testCases, err := readTestCases(testFilePath)
	if err != nil {
		return err
	}

	for _, testCase := range testCases {
		input, allow, name, err := parseRuleTestCase(testCase)
		if err != nil {
			return err
		}

		// Use the directory containing the rule file as the working directory
		workingDirectory := filepath.Dir(rule.Path)
		vm := setupJavascriptVM(workingDirectory, workingDirectory)
		_, err = vm.RunString(string(ruleContent))
		if err != nil {
			return fmt.Errorf("failed to load javascript rule %s: %w", rule.Path, err)
		}

		ruleFunction, ok := sobek.AssertFunction(vm.Get("rule"))
		if !ok {
			return fmt.Errorf("rule(...) function not found in %s", rule.Path)
		}

		res, err := ruleFunction(sobek.Undefined(), vm.ToValue(input))
		if err != nil {
			return fmt.Errorf("FAIL %s: rule() raised error: %w", name, err)
		}

		exported := res.Export()
		rs, ok := exported.(map[string]interface{})
		if !ok {
			return fmt.Errorf("FAIL %s: rule returned unexpected type %T", name, exported)
		}

		result, errors, parseErr := parseRuleResult(rs)
		if parseErr != nil {
			return fmt.Errorf("FAIL %s: %w", name, parseErr)
		}

		if result != allow {
			for _, errorMsg := range errors {
				log.Errorf("Error: %s", errorMsg)
			}
			return fmt.Errorf("FAIL %s: Expected %v, got: %v", name, allow, result)
		}
		log.Infof("PASS  %s ", name)
	}

	return nil
}

func runRegoTestCases(rule Rule) error {

	packageName := getPackageName(rule.Path)
	queryString := fmt.Sprintf("data.%s.allow", packageName)
	testFilePath := strings.Replace(rule.Path, ".rego", "_test.yaml", 1)

	testCases, err := readTestCases(testFilePath)
	if err != nil {
		return err
	}

	// Read and pre-process rego content once for all test cases
	regoFile, err := os.ReadFile(rule.Path)
	if err != nil {
		return err
	}
	// Pre-process rego content to quote rulenumber in metadata
	// This prevents YAML 1.1 octal interpretation of values like "002_0002"
	regoContent := quoteRegoMetadataRulenumber(string(regoFile))

	for _, testCase := range testCases {
		input, allow, name, err := parseRuleTestCase(testCase)
		if err != nil {
			return err
		}

		ctx := context.Background()

		r := rego.New(
			rego.Query(queryString),
			rego.Module(rule.Path, regoContent),
			rego.Input(input),
			rego.Trace(true),
		)

		rs, err := r.Eval(ctx)
		if err != nil {
			return fmt.Errorf("FAIL %s: rego eval error: %w", name, err)
		}

		log.Debugf("Result: %v", rs)
		if len(rs) == 0 || len(rs[0].Expressions) == 0 {
			return fmt.Errorf("FAIL %s: rego returned empty result", name)
		}

		result, ok := rs[0].Expressions[0].Value.(bool)
		if !ok {
			return fmt.Errorf("FAIL %s: rego allow result has unexpected type %T", name, rs[0].Expressions[0].Value)
		}

		if result != allow {
			log.Errorf("FAIL %s: Expected: %v, got: %v", name, allow, result)
			if len(rs[0].Expressions) > 1 {
				if errors, ok := rs[0].Expressions[1].Value.([]interface{}); ok {
					for _, errorMsg := range errors {
						log.Errorf("Error: %s", errorMsg)
					}
				}
			}
			return fmt.Errorf("FAIL %s: Expected: %v, got: %v", name, allow, result)
		}

		log.Infof("PASS  %s", name)
	}

	return nil
}

func parseRuleTestCase(testCase interface{}) (input map[string]interface{}, allow bool, name string, err error) {
	name = "unnamed test"

	switch tcMap := testCase.(type) {
	case map[interface{}]interface{}:
		if n, ok := tcMap["name"].(string); ok {
			name = n
		}
		inputRaw, ok := tcMap["input"].(map[interface{}]interface{})
		if !ok {
			return nil, false, name, fmt.Errorf("test case %q: input must be an object", name)
		}
		input = convertToStringKeyMap(inputRaw)
		allow, ok = tcMap["allow"].(bool)
		if !ok {
			return nil, false, name, fmt.Errorf("test case %q: allow must be a boolean", name)
		}
	case map[string]interface{}:
		if n, ok := tcMap["name"].(string); ok {
			name = n
		}
		inputVal := tcMap["input"]
		switch inputMap := inputVal.(type) {
		case map[interface{}]interface{}:
			input = convertToStringKeyMap(inputMap)
		case map[string]interface{}:
			input = inputMap
		default:
			return nil, false, name, fmt.Errorf("test case %q: unexpected input type: %T", name, inputVal)
		}
		var ok bool
		allow, ok = tcMap["allow"].(bool)
		if !ok {
			return nil, false, name, fmt.Errorf("test case %q: allow must be a boolean", name)
		}
	default:
		return nil, false, name, fmt.Errorf("unexpected testCase type: %T", testCase)
	}

	return input, allow, name, nil
}

// convertToStringKeyMap converts a map[interface{}]interface{} to map[string]interface{}
func convertToStringKeyMap(m map[interface{}]interface{}) map[string]interface{} {
	result := make(map[string]interface{})
	for k, v := range m {
		key := fmt.Sprintf("%v", k)
		switch val := v.(type) {
		case map[interface{}]interface{}:
			result[key] = convertToStringKeyMap(val)
		case []interface{}:
			result[key] = convertSlice(val)
		default:
			result[key] = v
		}
	}
	return result
}

// convertSlice converts a slice of interface{} to a slice of properly converted values
func convertSlice(s []interface{}) []interface{} {
	result := make([]interface{}, len(s))
	for i, v := range s {
		switch val := v.(type) {
		case map[interface{}]interface{}:
			result[i] = convertToStringKeyMap(val)
		case []interface{}:
			result[i] = convertSlice(val)
		default:
			result[i] = v
		}
	}
	return result
}

func getPackageName(rulePath string) string {
	fileContent, err := os.ReadFile(rulePath)
	if err != nil {
		return ""
	}

	lines := strings.Split(string(fileContent), "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "package ") {
			return strings.TrimSpace(strings.Split(line, " ")[1])
		}
	}
	return ""
}

func readTestCases(testFilePath string) ([]interface{}, error) {

	testFileContent, err := os.ReadFile(testFilePath)
	if err != nil {
		return nil, err
	}

	var data map[string]interface{}
	var node yaml.Node
	err = yaml.Unmarshal(testFileContent, &node)
	if err != nil {
		log.Errorf("Failed to parse test file %s: %v", testFilePath, err)
		return nil, err
	}
	err = node.Decode(&data)
	if err != nil {
		log.Errorf("Failed to decode test file %s: %v", testFilePath, err)
		return nil, err
	}
	rawCases, ok := data["TestCases"].([]interface{})
	if !ok {
		return nil, fmt.Errorf("test file %s: TestCases must be an array", testFilePath)
	}

	return rawCases, nil
}
