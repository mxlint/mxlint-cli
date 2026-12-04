package lint

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
	"gopkg.in/yaml.v3"
)

type typescriptRuleCacheEntry struct {
	hash string
	code string
}

var typescriptRuleCache = struct {
	mu      sync.RWMutex
	entries map[string]typescriptRuleCacheEntry
}{
	entries: make(map[string]typescriptRuleCacheEntry),
}

func hashRuleContent(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func formatEsbuildErrors(errors []api.Message) string {
	messages := api.FormatMessages(errors, api.FormatMessagesOptions{
		Kind:  api.ErrorMessage,
		Color: false,
	})
	return strings.Join(messages, "\n")
}

func transpileTypescriptRule(rulePath string) (string, error) {
	content, err := os.ReadFile(rulePath)
	if err != nil {
		return "", err
	}

	ruleHash := hashRuleContent(content)

	typescriptRuleCache.mu.RLock()
	cached, found := typescriptRuleCache.entries[rulePath]
	typescriptRuleCache.mu.RUnlock()
	if found && cached.hash == ruleHash {
		return cached.code, nil
	}

	result := api.Transform(string(content), api.TransformOptions{
		Loader:     api.LoaderTS,
		Target:     api.ES2019,
		Sourcefile: rulePath,
	})
	if len(result.Errors) > 0 {
		return "", fmt.Errorf("failed to transpile typescript rule %s: %s", rulePath, formatEsbuildErrors(result.Errors))
	}

	code := string(result.Code)

	typescriptRuleCache.mu.Lock()
	typescriptRuleCache.entries[rulePath] = typescriptRuleCacheEntry{
		hash: ruleHash,
		code: code,
	}
	typescriptRuleCache.mu.Unlock()

	return code, nil
}

func evalTestcase_Typescript(rulePath string, inputFilePath string, ruleNumber string, ignoreNoqa bool, modelSourcePath string) (*Testcase, error) {
	ruleContent, err := transpileTypescriptRule(rulePath)
	if err != nil {
		return nil, err
	}
	log.Debugf("ts file transpiled: \n%s", ruleContent)

	documentContent, err := os.ReadFile(inputFilePath)
	if err != nil {
		log.Errorf("Error reading YAML file %q (rule: %q): %s\n", inputFilePath, rulePath, err)
		return nil, err
	}

	// parse the input file as YAML
	var data map[string]interface{}
	var node yaml.Node
	err = yaml.Unmarshal(documentContent, &node)
	if err != nil {
		log.Errorf("Error parsing YAML file %q (rule: %q): %s\n", inputFilePath, rulePath, err)
		return nil, err
	}
	err = node.Decode(&data)
	if err != nil {
		log.Errorf("Error decoding YAML file %q (rule: %q): %s\n", inputFilePath, rulePath, err)
		return nil, err
	}

	// Check if this rule should be skipped based on noqa directives
	doc, _ := data["Documentation"].(string)
	shouldSkip, reason := shouldSkipRule(doc, ruleNumber, ignoreNoqa, inputFilePath, modelSourcePath)
	if shouldSkip {
		return &Testcase{
			Name:    inputFilePath,
			Time:    0,
			Skipped: &Skipped{Message: reason},
		}, nil
	}

	startTime := time.Now()

	// Use the modelsource path as the working directory, falling back to input file's directory
	workingDirectory := modelSourcePath
	if workingDirectory == "" {
		workingDirectory = filepath.Dir(inputFilePath)
	}
	allowedRoot := resolveAllowedRoot(modelSourcePath)
	vm := setupJavascriptVM(workingDirectory, allowedRoot)
	_, err = vm.RunString(ruleContent)
	duration := time.Since(startTime)
	durationSeconds := float64(duration.Nanoseconds()) / 1e9
	if err != nil {
		msg := fmt.Sprintf("Error loading typescript rule %s for inputfile %s: %v", rulePath, inputFilePath, err)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	ruleFunction, ok := sobek.AssertFunction(vm.Get("rule"))
	if !ok {
		msg := fmt.Sprintf("rule(...) function not found in rule file: %s", rulePath)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	res, err := ruleFunction(sobek.Undefined(), vm.ToValue(data))
	duration = time.Since(startTime)
	durationSeconds = float64(duration.Nanoseconds()) / 1e9
	if err != nil {
		msg := fmt.Sprintf("Error evaluating typescript rule %v for inputfile %v: %v", rulePath, inputFilePath, err)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	exported := res.Export()
	rs, ok := exported.(map[string]interface{})
	if !ok {
		msg := fmt.Sprintf("Invalid result from typescript rule %s for inputfile %s: expected object, got %T", rulePath, inputFilePath, exported)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	log.Debugf("Result: %v", rs)
	allow, errors, parseErr := parseRuleResult(rs)
	if parseErr != nil {
		msg := fmt.Sprintf("Invalid result from typescript rule %s for inputfile %s: %v", rulePath, inputFilePath, parseErr)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	testcase := &Testcase{
		Name:    inputFilePath,
		Time:    durationSeconds,
		Failure: failureFromRuleResult(allow, errors),
		Skipped: nil,
	}
	return testcase, nil
}

func parseRuleMetadata_Typescript(rulePath string) (*Rule, error) {

	log.Debugf("reading rule %s", rulePath)

	ruleContent, err := transpileTypescriptRule(rulePath)
	if err != nil {
		return nil, err
	}

	vm := sobek.New()
	_, err = vm.RunString(ruleContent)
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate typescript rule: %w", err)
	}

	metadata := vm.Get("metadata")
	if metadata == nil || sobek.IsUndefined(metadata) || sobek.IsNull(metadata) {
		return nil, fmt.Errorf("metadata object not defined")
	}
	metadataMap := metadata.ToObject(vm)
	if metadataMap == nil {
		return nil, fmt.Errorf("metadata must be an object")
	}
	getString := func(obj *sobek.Object, key string) string {
		value := obj.Get(key)
		if value == nil || sobek.IsUndefined(value) || sobek.IsNull(value) {
			return ""
		}
		return value.String()
	}

	var packageName string = rulePath
	var title string = getString(metadataMap, "title")
	var description string = getString(metadataMap, "description")
	if strings.TrimSpace(title) == "" || strings.TrimSpace(description) == "" {
		return nil, fmt.Errorf("metadata.title and metadata.description are required")
	}

	// custom metadata
	customValue := metadataMap.Get("custom")
	if customValue == nil || sobek.IsUndefined(customValue) || sobek.IsNull(customValue) {
		return nil, fmt.Errorf("metadata.custom object is required")
	}
	custom := customValue.ToObject(vm)
	if custom == nil {
		return nil, fmt.Errorf("metadata.custom must be an object")
	}
	var category string = getString(custom, "category")
	var severity string = getString(custom, "severity")
	var ruleNumber string = getString(custom, "rulenumber")
	var remediation string = getString(custom, "remediation")
	var ruleName string = getString(custom, "rulename")
	var pattern string = getString(custom, "input")
	if strings.TrimSpace(ruleNumber) == "" {
		return nil, fmt.Errorf("metadata.custom.rulenumber is required")
	}

	rule := &Rule{
		Title:       title,
		Description: description,
		Category:    category,
		Severity:    severity,
		RuleNumber:  ruleNumber,
		Remediation: remediation,
		RuleName:    ruleName,
		Path:        rulePath,
		Pattern:     pattern,
		PackageName: packageName,
		Language:    LanguageTypescript,
	}
	return rule, nil
}

func runTypescriptTestCases(rule Rule) error {
	ruleContent, err := transpileTypescriptRule(rule.Path)
	if err != nil {
		return err
	}

	testFilePath := strings.Replace(rule.Path, ".ts", "_test.yaml", 1)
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
		_, err = vm.RunString(ruleContent)
		if err != nil {
			return fmt.Errorf("failed to load typescript rule %s: %w", rule.Path, err)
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
