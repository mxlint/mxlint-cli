package lint

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const NOQA = "# noqa"
const NOQA_ALIAS = "#noqa"

func printTestsuite(ts Testsuite) {
	fmt.Printf("## %s\n", ts.Name)
	for _, tc := range ts.Testcases {
		result := "PASS"
		if tc.Failure != nil {
			result = "FAIL"
		}
		if tc.Skipped != nil {
			result = "SKIP"
		}
		fmt.Printf("%s (%.5fs) %s\n", result, tc.Time, tc.Name)
	}
	fmt.Println("")
}

type rulesLoadResult struct {
	Rules       []Rule
	Diagnostics []Diagnostic
}

// EvalAllWithResults evaluates all rules and returns the results
// This is similar to EvalAll but returns the results instead of just printing them
func EvalAllWithResults(rulesPath string, modelSourcePath string, xunitReport string, jsonFile string, ignoreNoqa bool, useCache bool, changedFiles []string) (interface{}, error) {
	result, err := evalAllInternal(rulesPath, modelSourcePath, xunitReport, jsonFile, ignoreNoqa, useCache, changedFiles)
	if err != nil && result.Testsuites == nil && result.Rules == nil && len(result.Diagnostics) == 0 {
		return nil, err
	}
	if err != nil {
		return result, err
	}
	return result, nil
}

func EvalAll(rulesPath string, modelSourcePath string, xunitReport string, jsonFile string, ignoreNoqa bool, useCache bool, changedFiles []string) error {
	_, err := evalAllInternal(rulesPath, modelSourcePath, xunitReport, jsonFile, ignoreNoqa, useCache, changedFiles)
	return err
}

func evalAllInternal(rulesPath string, modelSourcePath string, xunitReport string, jsonFile string, ignoreNoqa bool, useCache bool, changedFiles []string) (TestSuites, error) {
	loaded, err := readRulesMetadataWithDiagnostics(rulesPath)
	if err != nil {
		return TestSuites{Diagnostics: loaded.Diagnostics}, err
	}

	rules := loaded.Rules
	diagnostics := append([]Diagnostic{}, loaded.Diagnostics...)

	testsuites := make([]Testsuite, len(rules))
	var diagnosticsMu sync.Mutex

	var wg sync.WaitGroup
	var printMutex sync.Mutex

	originalPathMap := loadOriginalPathMap(modelSourcePath)

	maxConcurrency := effectiveLintConcurrency(len(rules))
	sem := make(chan struct{}, maxConcurrency)

	for i, rule := range rules {
		sem <- struct{}{}
		wg.Add(1)
		go func(index int, r Rule) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if recovered := recover(); recovered != nil {
					msg := fmt.Sprintf("Recovered panic while evaluating rule %s: %v", r.Path, recovered)
					log.Error(msg)
					diagnosticsMu.Lock()
					diagnostics = append(diagnostics, newDiagnostic(DiagnosticSeverityError, DiagnosticCodeRulePanic, msg, r.Path, ""))
					diagnosticsMu.Unlock()
					testsuites[index] = Testsuite{
						Name:     r.Path,
						Tests:    1,
						Failures: 1,
						Testcases: []Testcase{
							*runtimeTestcase(r.Path, 0, msg),
						},
					}
				}
			}()

			testsuite, suiteDiagnostics, evalErr := evalTestsuite(r, modelSourcePath, ignoreNoqa, useCache, changedFiles, originalPathMap)
			if len(suiteDiagnostics) > 0 {
				diagnosticsMu.Lock()
				diagnostics = append(diagnostics, suiteDiagnostics...)
				diagnosticsMu.Unlock()
			}
			if evalErr != nil {
				msg := fmt.Sprintf("Error evaluating rule %s: %v", r.Path, evalErr)
				log.Error(msg)
				diagnosticsMu.Lock()
				diagnostics = append(diagnostics, newDiagnostic(DiagnosticSeverityError, DiagnosticCodeRuleEval, msg, r.Path, ""))
				diagnosticsMu.Unlock()
				testsuites[index] = Testsuite{
					Name:     r.Path,
					Tests:    1,
					Failures: 1,
					Testcases: []Testcase{
						*runtimeTestcase(r.Path, 0, msg),
					},
				}
				return
			}

			printMutex.Lock()
			printTestsuite(*testsuite)
			printMutex.Unlock()

			testsuites[index] = *testsuite
		}(i, rule)
	}

	wg.Wait()

	failuresCount := 0
	for _, ts := range testsuites {
		failuresCount += ts.Failures
	}

	testsuitesContainer := TestSuites{
		Testsuites:  testsuites,
		Rules:       rules,
		Diagnostics: diagnostics,
	}

	if xunitReport != "" {
		if writeErr := writeXUnitReport(xunitReport, testsuitesContainer); writeErr != nil {
			msg := fmt.Sprintf("Failed to write xUnit report %s: %v", xunitReport, writeErr)
			log.Error(msg)
			testsuitesContainer.Diagnostics = append(testsuitesContainer.Diagnostics, newDiagnostic(DiagnosticSeverityError, DiagnosticCodeReportIO, msg, "", xunitReport))
		}
	}

	if jsonFile != "" {
		if writeErr := writeJSONReport(jsonFile, testsuitesContainer); writeErr != nil {
			msg := fmt.Sprintf("Failed to write JSON report %s: %v", jsonFile, writeErr)
			log.Error(msg)
			testsuitesContainer.Diagnostics = append(testsuitesContainer.Diagnostics, newDiagnostic(DiagnosticSeverityError, DiagnosticCodeReportIO, msg, "", jsonFile))
		}
	}

	for _, ts := range testsuites {
		if ts.Failures > 0 {
			log.Warningf("Rule %s: %d failures", ts.Name, ts.Failures)
			for _, tc := range ts.Testcases {
				if tc.Failure != nil {
					log.Warningf("  Document %s: %s", tc.Name, tc.Failure.Message)
				}
			}
		}
	}

	for _, d := range testsuitesContainer.Diagnostics {
		if d.Severity == DiagnosticSeverityError {
			log.Errorf("Diagnostic [%s]: %s", d.Code, d.Message)
		} else {
			log.Warningf("Diagnostic [%s]: %s", d.Code, d.Message)
		}
	}

	hasErrorDiagnostics := hasErrorSeverityDiagnostics(testsuitesContainer.Diagnostics)
	if failuresCount > 0 || hasErrorDiagnostics {
		log.Errorf("Lint summary: Found %d failures and %d diagnostics", failuresCount, len(testsuitesContainer.Diagnostics))
		return testsuitesContainer, fmt.Errorf("%d failures", failuresCount+countErrorDiagnostics(testsuitesContainer.Diagnostics))
	}

	log.Infof("Lint summary: All rules passed successfully!")
	log.Infof("Total rules evaluated: %d", len(rules))
	log.Infof("Total files checked: %d", countTotalTestcases(testsuites))
	return testsuitesContainer, nil
}

func writeXUnitReport(path string, suites TestSuites) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()

	encoder := xml.NewEncoder(file)
	encoder.Indent("", "  ")
	return encoder.Encode(suites)
}

func writeJSONReport(path string, suites TestSuites) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()

	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	return encoder.Encode(suites)
}

func hasErrorSeverityDiagnostics(diagnostics []Diagnostic) bool {
	for _, d := range diagnostics {
		if d.Severity == DiagnosticSeverityError {
			return true
		}
	}
	return false
}

func countErrorDiagnostics(diagnostics []Diagnostic) int {
	count := 0
	for _, d := range diagnostics {
		if d.Severity == DiagnosticSeverityError {
			count++
		}
	}
	return count
}

// countTotalTestcases returns the total number of testcases across all testsuites
func countTotalTestcases(testsuites []Testsuite) int {
	count := 0
	for _, ts := range testsuites {
		count += len(ts.Testcases)
	}
	return count
}

func evalTestsuite(rule Rule, modelSourcePath string, ignoreNoqa bool, useCache bool, changedFiles []string, originalPathMap map[string]string) (*Testsuite, []Diagnostic, error) {
	log.Debugf("evaluating rule %s", rule.Path)

	queryString := "data." + rule.PackageName
	testcases := make([]Testcase, 0)
	failuresCount := 0
	skippedCount := 0
	totalTime := 0.0
	var diagnostics []Diagnostic

	inputFiles, err := expandPaths(rule.Pattern, modelSourcePath)
	if err != nil {
		msg := fmt.Sprintf("Invalid input pattern for rule %s: %v", rule.Path, err)
		diagnostics = append(diagnostics, newDiagnostic(DiagnosticSeverityError, DiagnosticCodeRuleEval, msg, rule.Path, ""))
		suite := &Testsuite{
			Name:     rule.Path,
			Tests:    1,
			Failures: 1,
			Testcases: []Testcase{
				*runtimeTestcase(rule.Path, 0, msg),
			},
		}
		return suite, diagnostics, nil
	}
	inputFiles = filterInputFiles(inputFiles, normalizeChangedFilesSet(changedFiles))

	for _, inputFile := range inputFiles {
		var testcase *Testcase

		cacheKey, cacheKeyErr := createCacheKey(rule.Path, inputFile)
		if cacheKeyErr != nil {
			log.Debugf("Error creating cache key: %v", cacheKeyErr)
		}

		if cacheKey != nil && useCache && !ignoreNoqa {
			cachedTestcase, found := loadCachedTestcase(*cacheKey)
			if found {
				testcase = cachedTestcase
				log.Debugf("Using cached result for %s", inputFile)
			} else {
				testcase, err = evalTestcaseWithCaching(rule, queryString, inputFile, cacheKey, ignoreNoqa, modelSourcePath, useCache)
			}
		} else if cacheKey != nil {
			testcase, err = evalTestcaseWithCaching(rule, queryString, inputFile, cacheKey, ignoreNoqa, modelSourcePath, useCache)
		} else {
			testcase, err = evalTestcaseDirect(rule, queryString, inputFile, ignoreNoqa, modelSourcePath)
		}

		if err != nil {
			msg := fmt.Sprintf("Error evaluating %s against %s: %v", rule.Path, inputFile, err)
			log.Error(msg)
			diagnostics = append(diagnostics, newDiagnostic(DiagnosticSeverityError, DiagnosticCodeRuleEval, msg, rule.Path, inputFile))
			testcase = runtimeTestcase(inputFile, 0, msg)
			err = nil
		}

		// Normalize testcase name for output consistency regardless of cache source.
		testcase.Name = formatTestcaseName(inputFile, modelSourcePath)
		testcase.OriginalPath = resolveOriginalPath(testcase.Name, originalPathMap)

		if testcase.Failure != nil {
			failuresCount++
		}

		if testcase.Skipped != nil {
			skippedCount++
		}

		totalTime += testcase.Time
		testcases = append(testcases, *testcase)
	}

	// Set classname on all testcases for GitLab Suite column display
	suiteName := fmt.Sprintf("%s - %s", rule.RuleNumber, rule.Title)
	for i := range testcases {
		testcases[i].Classname = suiteName
	}

	testsuite := &Testsuite{
		Name:      rule.Path,
		Tests:     len(testcases),
		Failures:  failuresCount,
		Skipped:   skippedCount,
		Time:      totalTime,
		Testcases: testcases,
	}

	return testsuite, diagnostics, nil
}

func evalTestcaseDirect(rule Rule, queryString string, inputFile string, ignoreNoqa bool, modelSourcePath string) (*Testcase, error) {
	if rule.Language == LanguageRego {
		return evalTestcase_Rego(rule.Path, queryString, inputFile, rule.RuleNumber, ignoreNoqa, modelSourcePath)
	}
	if rule.Language == LanguageJavascript {
		return evalTestcase_Javascript(rule.Path, inputFile, rule.RuleNumber, ignoreNoqa, modelSourcePath)
	}
	if rule.Language == LanguageTypescript {
		return evalTestcase_Typescript(rule.Path, inputFile, rule.RuleNumber, ignoreNoqa, modelSourcePath)
	}
	return nil, fmt.Errorf("unsupported rule language %q", rule.Language)
}

// evalTestcaseWithCaching evaluates a testcase and saves the result to cache
func evalTestcaseWithCaching(rule Rule, queryString string, inputFile string, cacheKey *CacheKey, ignoreNoqa bool, modelSourcePath string, useCache bool) (*Testcase, error) {
	testcase, err := evalTestcaseDirect(rule, queryString, inputFile, ignoreNoqa, modelSourcePath)
	if err != nil {
		return nil, err
	}

	// Only save to cache when useCache is true and ignoreNoqa is false
	// When ignoreNoqa is true, the result might differ from the normal behavior
	if useCache && !ignoreNoqa && cacheKey != nil {
		if cacheErr := saveCachedTestcase(*cacheKey, testcase); cacheErr != nil {
			log.Debugf("Error saving to cache: %v", cacheErr)
			// Don't fail the evaluation if cache save fails
		}
	}

	return testcase, nil
}

func formatTestcaseName(inputFilePath string, modelSourcePath string) string {
	trimmedInput := strings.TrimSpace(inputFilePath)
	if trimmedInput == "" {
		return ""
	}

	if modelSourcePath != "" {
		if relPath, err := filepath.Rel(modelSourcePath, inputFilePath); err == nil {
			normalized := filepath.ToSlash(relPath)
			if normalized != "." && !strings.HasPrefix(normalized, "../") {
				return normalized
			}
		}
	}

	return filepath.ToSlash(filepath.Base(inputFilePath))
}

func ReadRulesMetadata(rulesPath string) ([]Rule, error) {
	loaded, err := readRulesMetadataWithDiagnostics(rulesPath)
	if err != nil {
		return nil, err
	}
	return loaded.Rules, nil
}

func readRulesMetadataWithDiagnostics(rulesPath string) (rulesLoadResult, error) {
	result := rulesLoadResult{
		Rules:       make([]Rule, 0),
		Diagnostics: make([]Diagnostic, 0),
	}

	walkErr := filepath.Walk(rulesPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		name := info.Name()
		var (
			rule     *Rule
			parseErr error
		)

		switch {
		case !strings.HasSuffix(name, "_test.rego") && strings.HasSuffix(name, ".rego"):
			rule, parseErr = parseRuleMetadata_Rego(path)
		case !strings.HasSuffix(name, "_test.js") && strings.HasSuffix(name, ".js"):
			rule, parseErr = parseRuleMetadata_Javascript(path)
		case !strings.HasSuffix(name, "_test.ts") && strings.HasSuffix(name, ".ts"):
			rule, parseErr = parseRuleMetadata_Typescript(path)
		default:
			return nil
		}

		if parseErr != nil {
			msg := fmt.Sprintf("failed to parse rule metadata for %s: %v", path, parseErr)
			log.Warningf("%s", msg)
			result.Diagnostics = append(result.Diagnostics, newDiagnostic(DiagnosticSeverityError, DiagnosticCodeRuleLoad, msg, path, path))
			return nil
		}
		result.Rules = append(result.Rules, *rule)
		return nil
	})
	if walkErr != nil {
		return result, walkErr
	}
	return result, nil
}
