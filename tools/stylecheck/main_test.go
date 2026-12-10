// File: tools/stylecheck/main_test.go
// Author: TASK-4
// Purpose: Unit, fuzz and benchmark tests for the style checker. Each rule
//   gets one source that passes and at least one that must fail, so a
//   broken rule cannot silently pass everything.
// Imports:
//   - os: MkdirAll and WriteFile for the temporary repository test
//   - path/filepath: Join for temporary file paths
//   - strings: Contains and Join for building and matching sources
//   - testing: T, F and B for tests, fuzzing and benchmarks
// Exports:
//   - none

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// validSourceLines is a Go file that follows every rule; the failing cases
// are small edits of it.
// Author: TASK-4
var validSourceLines = []string{
	"// File: sample/sample.go",
	"// Author: TASK-4",
	"// Purpose: A sample file used by the stylecheck tests.",
	"// Imports:",
	"//   - strings: ToUpper for the sample function",
	"// Exports:",
	"//   - Shout",
	"//   - Speaker",
	"//   - Speaker.Speak",
	"",
	"package sample",
	"",
	"import \"strings\"",
	"",
	"// Speaker is a sample interface.",
	"// Author: TASK-4",
	"type Speaker interface {",
	"\t// Speak returns a greeting.",
	"\tSpeak() string",
	"}",
	"",
	"// Shout returns its input in upper case.",
	"// Author: TASK-4",
	"// Time: O(n) in the length of the input.",
	"// Space: O(n) for the result.",
	"// Syscalls: none",
	"func Shout(inputText string) string {",
	"\treturn strings.ToUpper(inputText)",
	"}",
	"",
	"// Speak returns a fixed greeting.",
	"// Author: TASK-1, TASK-4",
	"// Time: O(1).",
	"// Space: O(1).",
	"// Syscalls: none",
	"func (speakerValue Speaker) Speak() string {",
	"\treturn \"hello\"",
	"}",
}

// joinedValidSource returns validSourceLines as one source string.
// Author: TASK-4
// Time: O(n) in the total length of the lines.
// Space: O(n) for the joined string.
// Syscalls: none
func joinedValidSource() string {
	return strings.Join(validSourceLines, "\n") + "\n"
}

// replaceOnce returns source with the first occurrence of oldText replaced,
// and fails the test if oldText is absent, so a stale case cannot pass.
// Author: TASK-4
// Time: O(n) in the length of the source.
// Space: O(n) for the new string.
// Syscalls: none
func replaceOnce(testState *testing.T, source, oldText, newText string) string {
	testState.Helper()
	if !strings.Contains(source, oldText) {
		testState.Fatalf("test case is stale: %q not found in the valid source", oldText)
	}
	return strings.Replace(source, oldText, newText, 1)
}

// TestValidSourceHasNoProblems checks that the reference source passes.
// Author: TASK-4
func TestValidSourceHasNoProblems(testState *testing.T) {
	if foundProblems := checkFileContent("sample/sample.go", []byte(joinedValidSource())); len(foundProblems) != 0 {
		testState.Fatalf("expected no problems, got %v", foundProblems)
	}
}

// TestEachRuleCatchesItsViolation edits the valid source to break one rule
// at a time and checks that exactly that rule is reported.
// Author: TASK-4
func TestEachRuleCatchesItsViolation(testState *testing.T) {
	validSource := joinedValidSource()
	failingCases := []struct {
		caseName         string
		brokenSource     string
		expectedRuleName string
		expectedFragment string
	}{
		{"non ASCII in comment", replaceOnce(testState, validSource, "A sample file", "A s\u00e4mple file"), "ascii-only", "non-ASCII"},
		{"missing file label", replaceOnce(testState, validSource, "// File: sample/sample.go\n", ""), "file-header", "\"File:\" line"},
		{"wrong file label", replaceOnce(testState, validSource, "File: sample/sample.go", "File: sample/other.go"), "file-header", "must be sample/sample.go"},
		{"bad author", replaceOnce(testState, validSource, "// Author: TASK-4\n// Purpose", "// Author: Yazdan\n// Purpose"), "file-header", "Author"},
		{"import not listed", replaceOnce(testState, validSource, "//   - strings: ToUpper for the sample function\n", ""), "file-header", "\"strings\" is missing"},
		{"stale export listed", replaceOnce(testState, validSource, "//   - Shout\n", "//   - Shout\n//   - Whisper\n"), "file-header", "\"Whisper\""},
		{"method not listed", replaceOnce(testState, validSource, "//   - Speaker.Speak\n", ""), "file-header", "\"Speaker.Speak\" is missing"},
		{"function without doc", replaceOnce(testState, validSource, "// Shout returns its input in upper case.\n// Author: TASK-4\n// Time: O(n) in the length of the input.\n// Space: O(n) for the result.\n// Syscalls: none\n", ""), "doc-comment", "Shout has no doc comment"},
		{"doc not starting with name", replaceOnce(testState, validSource, "// Shout returns", "// Returns"), "doc-comment", "must start with \"Shout \""},
		{"missing syscalls label", replaceOnce(testState, validSource, "// Space: O(n) for the result.\n// Syscalls: none\n", "// Space: O(n) for the result.\n"), "doc-comment", "\"Syscalls:\""},
		{"missing time label", replaceOnce(testState, validSource, "// Time: O(1).\n", ""), "doc-comment", "\"Time:\""},
		{"interface method without doc", replaceOnce(testState, validSource, "\t// Speak returns a greeting.\n", ""), "doc-comment", "every method of Speaker"},
		{"comment inside body", replaceOnce(testState, validSource, "\treturn strings.ToUpper(inputText)", "\t// shout it\n\treturn strings.ToUpper(inputText)"), "no-body-comments", "not allowed"},
	}
	for _, failingCase := range failingCases {
		testState.Run(failingCase.caseName, func(subtestState *testing.T) {
			foundProblems := checkFileContent("sample/sample.go", []byte(failingCase.brokenSource))
			for _, foundProblem := range foundProblems {
				if foundProblem.ruleName == failingCase.expectedRuleName && strings.Contains(foundProblem.message, failingCase.expectedFragment) {
					return
				}
			}
			subtestState.Fatalf("expected a %q problem containing %q, got %v", failingCase.expectedRuleName, failingCase.expectedFragment, foundProblems)
		})
	}
}

// TestTestFunctionsNeedOnlyAuthor checks the relaxed rule for test runner
// functions and that they are not required in the Exports section.
// Author: TASK-4
func TestTestFunctionsNeedOnlyAuthor(testState *testing.T) {
	testSource := strings.Join([]string{
		"// File: sample/sample_test.go",
		"// Author: TASK-2",
		"// Purpose: A sample test file.",
		"// Imports:",
		"//   - testing: T",
		"// Exports:",
		"//   - none",
		"",
		"package sample",
		"",
		"import \"testing\"",
		"",
		"// TestNothing does nothing.",
		"// Author: TASK-2",
		"func TestNothing(testState *testing.T) {}",
	}, "\n") + "\n"
	if foundProblems := checkFileContent("sample/sample_test.go", []byte(testSource)); len(foundProblems) != 0 {
		testState.Fatalf("expected no problems, got %v", foundProblems)
	}
}

// TestRepositoryWalkHonoursExemptList builds a small repository on disk and
// checks that exempt files and testdata are skipped while others are not.
// Author: TASK-4
func TestRepositoryWalkHonoursExemptList(testState *testing.T) {
	repositoryRoot := testState.TempDir()
	filesToCreate := map[string]string{
		".style-exempt":          "# template files\nteacher/\nlegacy.txt\n",
		"teacher/old.go":         "package teacher // \u00e7\n",
		"legacy.txt":             "\u015fey\n",
		"mine/testdata/tale.txt": "\u00f6yk\u00fc\n",
		"mine/notes.md":          "caf\u00e9\n",
		"mine/picture.png":       "\u00ff\u00fe",
	}
	for relativePath, fileContent := range filesToCreate {
		absolutePath := filepath.Join(repositoryRoot, relativePath)
		if mkdirError := os.MkdirAll(filepath.Dir(absolutePath), 0o755); mkdirError != nil {
			testState.Fatal(mkdirError)
		}
		if writeError := os.WriteFile(absolutePath, []byte(fileContent), 0o644); writeError != nil {
			testState.Fatal(writeError)
		}
	}
	foundProblems, checkerError := checkRepository(repositoryRoot)
	if checkerError != nil {
		testState.Fatal(checkerError)
	}
	if len(foundProblems) != 1 || !strings.HasPrefix(foundProblems[0].location, "mine/notes.md:1:") {
		testState.Fatalf("expected exactly one problem in mine/notes.md, got %v", foundProblems)
	}
}

// FuzzCheckFileContent feeds arbitrary bytes to the checker; it must never
// panic, whatever the input.
// Author: TASK-4
func FuzzCheckFileContent(fuzzState *testing.F) {
	fuzzState.Add([]byte(joinedValidSource()))
	fuzzState.Add([]byte("package x\nfunc f() { /* c */ }\n"))
	fuzzState.Add([]byte{0xff, 0x00, '\n'})
	fuzzState.Add([]byte(joinedValidSource() + "func () Broken() {}\n"))
	fuzzState.Fuzz(func(fuzzTarget *testing.T, fuzzedContent []byte) {
		checkFileContent("fuzz/fuzz.go", fuzzedContent)
	})
}

// BenchmarkCheckGoSource measures checking one valid file.
// Author: TASK-4
func BenchmarkCheckGoSource(benchmarkState *testing.B) {
	sourceBytes := []byte(joinedValidSource())
	for benchmarkState.Loop() {
		checkFileContent("sample/sample.go", sourceBytes)
	}
}
