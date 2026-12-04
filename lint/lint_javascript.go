package lint

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/grafana/sobek"
	"gopkg.in/yaml.v3"
)

// resolvePath resolves the given path relative to the working directory and validates
// that it stays within the allowed root. Returns the absolute path or an error.
func resolvePath(pathArg string, workingDirectory string, allowedRoot string) (string, error) {
	if allowedRoot == "" {
		allowedRoot = workingDirectory
	}
	// Resolve the path relative to working directory
	var fullPath string
	if filepath.IsAbs(pathArg) {
		fullPath = pathArg
	} else {
		fullPath = filepath.Join(workingDirectory, pathArg)
	}

	// Convert both paths to absolute and clean them to resolve any ".." or "." components
	absFullPath, err := filepath.Abs(fullPath)
	if err != nil {
		return "", fmt.Errorf("failed to resolve path: %w", err)
	}
	absFullPath = filepath.Clean(absFullPath)

	absAllowedRoot, err := filepath.Abs(allowedRoot)
	if err != nil {
		return "", fmt.Errorf("failed to resolve working directory: %w", err)
	}
	absAllowedRoot = filepath.Clean(absAllowedRoot)

	// Check that the resolved path is within the allowed root
	relPath, err := filepath.Rel(absAllowedRoot, absFullPath)
	if err != nil {
		return "", fmt.Errorf("failed to resolve path: %w", err)
	}
	if relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside modelsource root %q", absFullPath, absAllowedRoot)
	}

	return absFullPath, nil
}

// readYAMLDocumentFromPath reads a YAML file and decodes it into a map suitable for JavaScript rules.
func readYAMLDocumentFromPath(absPath string) (map[string]interface{}, error) {
	documentContent, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}

	var data map[string]interface{}
	var node yaml.Node
	err = yaml.Unmarshal(documentContent, &node)
	if err != nil {
		return nil, err
	}
	err = node.Decode(&data)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// readJSONDocumentFromPath reads a JSON file and decodes it into a value suitable for JavaScript rules.
func readJSONDocumentFromPath(absPath string) (interface{}, error) {
	documentContent, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}

	var data interface{}
	err = json.Unmarshal(documentContent, &data)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// setupJavascriptVM creates a new sobek VM with the mxlint object exposed.
// The mxlint object provides utility functions for JavaScript rules:
//   - mxlint.io.readfile(path): Reads a file and returns its contents as a string.
//     The path is resolved relative to the workingDirectory.
//   - mxlint.io.readYaml(path): Reads a YAML file and returns its parsed content as an object.
//     The path is resolved relative to the workingDirectory.
//   - mxlint.io.readJson(path): Reads a JSON file and returns its parsed content.
//     The path is resolved relative to the workingDirectory.
//   - mxlint.io.listdir(path): Lists the contents of a directory and returns an array of filenames.
//     The path is resolved relative to the workingDirectory.
//   - mxlint.io.isdir(path): Returns true if the path is a directory, false otherwise.
//     The path is resolved relative to the workingDirectory.
func setupJavascriptVM(workingDirectory string, allowedRoot string) *sobek.Runtime {
	vm := sobek.New()

	// Create the mxlint object
	mxlint := vm.NewObject()
	vm.Set("mxlint", mxlint)

	// Create the io sub-object
	io := vm.NewObject()
	mxlint.Set("io", io)

	// Set the readfile function
	io.Set("readfile", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.readfile requires a file path argument")))
		}
		filepathArg := call.Argument(0).String()

		absPath, err := resolvePath(filepathArg, workingDirectory, allowedRoot)
		if err != nil {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.readfile: %w", err)))
		}

		content, err := os.ReadFile(absPath)
		if err != nil {
			panic(vm.NewGoError(err))
		}
		return vm.ToValue(string(content))
	})

	// Set the readYaml function
	io.Set("readYaml", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.readYaml requires a file path argument")))
		}
		filepathArg := call.Argument(0).String()

		absPath, err := resolvePath(filepathArg, workingDirectory, allowedRoot)
		if err != nil {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.readYaml: %w", err)))
		}

		data, err := readYAMLDocumentFromPath(absPath)
		if err != nil {
			panic(vm.NewGoError(err))
		}
		return vm.ToValue(data)
	})

	// Set the readJson function
	io.Set("readJson", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.readJson requires a file path argument")))
		}
		filepathArg := call.Argument(0).String()

		absPath, err := resolvePath(filepathArg, workingDirectory, allowedRoot)
		if err != nil {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.readJson: %w", err)))
		}

		data, err := readJSONDocumentFromPath(absPath)
		if err != nil {
			panic(vm.NewGoError(err))
		}
		return vm.ToValue(data)
	})

	// Set the listdir function
	io.Set("listdir", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.listdir requires a directory path argument")))
		}
		dirpathArg := call.Argument(0).String()

		absPath, err := resolvePath(dirpathArg, workingDirectory, allowedRoot)
		if err != nil {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.listdir: %w", err)))
		}

		entries, err := os.ReadDir(absPath)
		if err != nil {
			panic(vm.NewGoError(err))
		}

		// Convert directory entries to a slice of names
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}

		return vm.ToValue(names)
	})

	// Set the isdir function
	io.Set("isdir", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.isdir requires a path argument")))
		}
		pathArg := call.Argument(0).String()

		absPath, err := resolvePath(pathArg, workingDirectory, allowedRoot)
		if err != nil {
			panic(vm.NewGoError(fmt.Errorf("mxlint.io.isdir: %w", err)))
		}

		info, err := os.Stat(absPath)
		if err != nil {
			if os.IsNotExist(err) {
				return vm.ToValue(false)
			}
			panic(vm.NewGoError(err))
		}

		return vm.ToValue(info.IsDir())
	})

	return vm
}

func evalTestcase_Javascript(rulePath string, inputFilePath string, ruleNumber string, ignoreNoqa bool, modelSourcePath string) (*Testcase, error) {
	ruleContent, _ := os.ReadFile(rulePath)
	log.Debugf("js file: \n%s", ruleContent)

	data, err := readYAMLDocumentFromPath(inputFilePath)
	if err != nil {
		log.Errorf("Error reading YAML file %q (rule: %q): %s\n", inputFilePath, rulePath, err)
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
	_, err = vm.RunString(string(ruleContent))
	duration := time.Since(startTime)
	durationSeconds := float64(duration.Nanoseconds()) / 1e9
	if err != nil {
		msg := fmt.Sprintf("Error loading javascript rule %s for inputfile %s: %v", rulePath, inputFilePath, err)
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
		msg := fmt.Sprintf("Error evaluating javascript rule %v for inputfile %v: %v", rulePath, inputFilePath, err)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	exported := res.Export()
	rs, ok := exported.(map[string]interface{})
	if !ok {
		msg := fmt.Sprintf("Invalid result from javascript rule %s for inputfile %s: expected object, got %T", rulePath, inputFilePath, exported)
		log.Error(msg)
		return runtimeTestcase(inputFilePath, durationSeconds, msg), nil
	}

	log.Debugf("Result: %v", rs)
	allow, errors, parseErr := parseRuleResult(rs)
	if parseErr != nil {
		msg := fmt.Sprintf("Invalid result from javascript rule %s for inputfile %s: %v", rulePath, inputFilePath, parseErr)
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

func parseRuleMetadata_Javascript(rulePath string) (*Rule, error) {

	log.Debugf("reading rule %s", rulePath)

	// read the rule file
	ruleContent, err := os.ReadFile(rulePath)
	if err != nil {
		return nil, err
	}

	// use sobek to extract the metadata from the rule
	vm := sobek.New()
	_, err = vm.RunString(string(ruleContent))
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate javascript rule: %w", err)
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
		Language:    LanguageJavascript,
	}
	return rule, nil
}
