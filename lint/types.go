package lint

import "encoding/xml"

type TestSuites struct {
	XMLName      xml.Name     `xml:"testsuites" json:"-"`
	Testsuites   []Testsuite  `xml:"testsuite" json:"testsuites"`
	Rules        []Rule       `xml:"-" json:"rules"`
	Diagnostics  []Diagnostic `xml:"-" json:"diagnostics,omitempty"`
}

type Testsuite struct {
	XMLName   xml.Name   `xml:"testsuite" json:"-"`
	Name      string     `xml:"name,attr" json:"name"`
	Tests     int        `xml:"tests,attr" json:"tests"`
	Failures  int        `xml:"failures,attr" json:"failures"`
	Skipped   int        `xml:"skipped,attr" json:"skipped"`
	Time      float64    `xml:"time,attr" json:"time"`
	Testcases []Testcase `xml:"testcase" json:"testcases"`
}

type Testcase struct {
	XMLName      xml.Name `xml:"testcase" json:"-"`
	Name         string   `xml:"name,attr" json:"name"`
	Classname    string   `xml:"classname,attr,omitempty" json:"classname,omitempty"`
	OriginalPath string   `xml:"originalPath,attr,omitempty" json:"originalPath,omitempty"`
	Time         float64  `xml:"time,attr" json:"time"`
	Failure      *Failure `xml:"failure,omitempty" json:"failure,omitempty"`
	Skipped      *Skipped `xml:"skipped,omitempty" json:"skipped,omitempty"`
}

type Failure struct {
	Message string `xml:"message,attr" json:"message"`
	Type    string `xml:"type,attr" json:"type"`
	Data    string `xml:",chardata" json:"-"`
}

type Skipped struct {
	Message string `xml:"message,attr" json:"message"`
}

// Diagnostic is a run-level or rule-load issue that is not tied to a document finding.
type Diagnostic struct {
	Severity string `json:"severity"` // error | warning
	Code     string `json:"code"`
	Message  string `json:"message"`
	RulePath string `json:"rulePath,omitempty"`
	File     string `json:"file,omitempty"`
}

const (
	LanguageRego       = "rego"
	LanguageJavascript = "javascript"
	LanguageTypescript = "typescript"
)

const (
	FailureTypeAssertion = "AssertionError"
	FailureTypeRuntime   = "RuntimeError"
)

const (
	DiagnosticSeverityError   = "error"
	DiagnosticSeverityWarning = "warning"
)

const (
	DiagnosticCodeRuleLoad     = "RULE_LOAD"
	DiagnosticCodeRuleRuntime  = "RULE_RUNTIME"
	DiagnosticCodeModelExport  = "MODEL_EXPORT"
	DiagnosticCodeReportIO     = "REPORT_IO"
	DiagnosticCodeRulePanic    = "RULE_PANIC"
	DiagnosticCodeRuleEval     = "RULE_EVAL"
)

type Rule struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Category    string `json:"category"`
	Severity    string `json:"severity"`
	RuleNumber  string `json:"ruleNumber"`
	Remediation string `json:"remediation"`
	RuleName    string `json:"ruleName"`
	Path        string `json:"path"`
	Pattern     string `json:"pattern"`
	PackageName string `json:"packageName"`
	Language    string `json:"language"`
}
