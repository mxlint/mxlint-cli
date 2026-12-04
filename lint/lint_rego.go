package lint

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/open-policy-agent/opa/rego"
	"gopkg.in/yaml.v3"
)

func evalTestcase_Rego(rulePath string, queryString string, inputFilePath string, ruleNumber string, ignoreNoqa bool, modelSourcePath string) (*Testcase, error) {
	regoFile, _ := os.ReadFile(rulePath)
	log.Debugf("rego file: \n%s", regoFile)

	// Pre-process rego content to quote rulenumber in metadata
	// This prevents YAML 1.1 octal interpretation of values like "002_0002"
	regoContent := quoteRegoMetadataRulenumber(string(regoFile))

	yamlFile, err := os.ReadFile(inputFilePath)
	if err != nil {
		log.Errorf("Error reading YAML file %q (rule: %q): %s\n", inputFilePath, rulePath, err)
		return nil, err
	}

	var data map[string]interface{}
	var node yaml.Node
	err = yaml.Unmarshal(yamlFile, &node)
	if err != nil {
		log.Errorf("Error parsing YAML file %q (rule: %q): %s\n", inputFilePath, rulePath, err)
		return nil, err
	}
	err = node.Decode(&data)
	if err != nil {
		log.Errorf("Error decoding YAML file %q (rule: %q): %s\n", inputFilePath, rulePath, err)
		return nil, err
	}

	doc, _ := data["Documentation"].(string)
	shouldSkip, reason := shouldSkipRule(doc, ruleNumber, ignoreNoqa, inputFilePath, modelSourcePath)
	if shouldSkip {
		return &Testcase{
			Name:    inputFilePath,
			Time:    0,
			Skipped: &Skipped{Message: reason},
		}, nil
	}

	ctx := context.Background()

	startTime := time.Now()
	regoOptions := []func(*rego.Rego){
		rego.Query(queryString),
		rego.Module(rulePath, regoContent),
		rego.Input(data),
	}
	if regoTraceEnabled() {
		regoOptions = append(regoOptions, rego.Trace(true))
	}
	r := rego.New(regoOptions...)

	rs, err := r.Eval(ctx)
	duration := time.Since(startTime)
	durationSeconds := float64(duration.Nanoseconds()) / 1e9
	if err != nil {
		msg := fmt.Sprintf("Error evaluating rego rule %s for inputfile %s: %v", rulePath, inputFilePath, err)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	log.Debugf("Result: %v", rs)
	if len(rs) == 0 || len(rs[0].Expressions) == 0 {
		msg := fmt.Sprintf("Rego rule %s returned empty result for inputfile %s", rulePath, inputFilePath)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	rsmap, ok := rs[0].Expressions[0].Value.(map[string]interface{})
	if !ok {
		msg := fmt.Sprintf("Rego rule %s returned unexpected result type %T for inputfile %s (expected object with allow/errors)", rulePath, rs[0].Expressions[0].Value, inputFilePath)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	allow, errors, parseErr := parseRuleResult(rsmap)
	if parseErr != nil {
		msg := fmt.Sprintf("Invalid result from rego rule %s for inputfile %s: %v", rulePath, inputFilePath, parseErr)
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

func parseRuleMetadata_Rego(rulePath string) (*Rule, error) {

	log.Debugf("reading rule %s", rulePath)

	// read the rule file
	ruleContent, err := os.ReadFile(rulePath)
	if err != nil {
		return nil, err
	}

	var packageName string = ""
	var pattern string = ""
	var title string = ""
	var description string = ""
	var category string = ""
	var severity string = ""
	var ruleNumber string = ""
	var remediation string = ""
	var ruleName string = ""

	lines := strings.Split(string(ruleContent), "\n")

	// extract package name and collect metadata block
	var metadataLines []string
	inMetadata := false

	for _, line := range lines {
		tokens := strings.Split(line, "package ")
		if len(tokens) > 1 && packageName == "" {
			packageName = strings.TrimSpace(tokens[1])
		}

		// look for OPA metadata marker
		if strings.TrimSpace(line) == "# METADATA" {
			inMetadata = true
			continue
		}

		// collect metadata comment lines
		if inMetadata {
			if strings.HasPrefix(line, "# ") {
				metadataLines = append(metadataLines, strings.TrimPrefix(line, "# "))
			} else if strings.HasPrefix(line, "#") && strings.TrimSpace(line) == "#" {
				metadataLines = append(metadataLines, "")
			} else {
				inMetadata = false
			}
		}
	}

	// parse metadata as YAML
	if len(metadataLines) > 0 {
		yamlContent := strings.Join(metadataLines, "\n")
		log.Debugf("Parsing metadata YAML:\n%s", yamlContent)

		var metadata struct {
			Title       string `yaml:"title"`
			Description string `yaml:"description"`
			Custom      struct {
				Category    string `yaml:"category"`
				RuleName    string `yaml:"rulename"`
				Severity    string `yaml:"severity"`
				RuleNumber  string `yaml:"rulenumber"`
				Remediation string `yaml:"remediation"`
				Input       string `yaml:"input"`
			} `yaml:"custom"`
		}

		err = yaml.Unmarshal([]byte(yamlContent), &metadata)
		if err != nil {
			return nil, fmt.Errorf("error parsing metadata YAML: %w", err)
		}
		title = metadata.Title
		description = metadata.Description
		category = metadata.Custom.Category
		ruleName = metadata.Custom.RuleName
		severity = metadata.Custom.Severity
		ruleNumber = metadata.Custom.RuleNumber
		remediation = metadata.Custom.Remediation
		pattern = metadata.Custom.Input
	}

	if strings.TrimSpace(packageName) == "" {
		return nil, fmt.Errorf("package name is required")
	}
	if strings.TrimSpace(title) == "" || strings.TrimSpace(description) == "" {
		return nil, fmt.Errorf("metadata.title and metadata.description are required")
	}
	if strings.TrimSpace(ruleNumber) == "" {
		return nil, fmt.Errorf("metadata.custom.rulenumber is required")
	}
	if strings.TrimSpace(pattern) == "" {
		return nil, fmt.Errorf("metadata.custom.input is required")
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
		Language:    LanguageRego,
	}
	return rule, nil
}
