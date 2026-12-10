// File: tools/stylecheck/main.go
// Author: TASK-4
// Purpose: Enforces the repository style rules written in CONTRIBUTING.md
//   that gofumpt, goimports and golangci-lint cannot check: ASCII-only
//   files, the mandatory file header, doc comments with Author, Time,
//   Space and Syscalls labels, documented struct fields and interface
//   methods, and no comments inside function bodies. Files listed in
//   .style-exempt (the course template) are skipped.
// Imports:
//   - errors: Is, to tell a missing exempt list from a read error
//   - fmt: Sprintf and Fprintf for problem reports
//   - go/ast: syntax tree types for declarations and comments
//   - go/parser: ParseFile with comments
//   - go/token: FileSet and Pos for line and column numbers
//   - io/fs: WalkDir callback types and ErrNotExist
//   - os: ReadFile, Exit, Stderr
//   - path/filepath: WalkDir, Rel, ToSlash, Ext
//   - regexp: patterns for header labels and doc comment labels
//   - sort: stable ordering of reported problems
//   - strings: prefix, suffix and field helpers
// Exports:
//   - none

package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// exemptListFileName is the repository-relative path of the list of
// template-owned paths that the checker skips.
// Author: TASK-4
const exemptListFileName = ".style-exempt"

// skippedDirectoryNames are directory base names that are never walked:
// version control data, build output and test fixtures (fixtures may hold
// Turkish text on purpose).
// Author: TASK-4
var skippedDirectoryNames = map[string]bool{".git": true, "bin": true, "testdata": true}

// binaryFileExtensions are file extensions that are not text and are
// therefore not checked for ASCII.
// Author: TASK-4
var binaryFileExtensions = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".pdf": true}

// Doc comment and header label patterns shared by all checks.
// Author: TASK-4
var (
	authorLinePattern      = regexp.MustCompile(`^Author: TASK-[1-4](, TASK-[1-4])*$`)
	timeLinePattern        = regexp.MustCompile(`^Time: O\(.+\)`)
	spaceLinePattern       = regexp.MustCompile(`^Space: O\(.+\)`)
	syscallsLinePattern    = regexp.MustCompile(`^Syscalls: \S`)
	headerLabelPattern     = regexp.MustCompile(`^(File|Author|Purpose|Imports|Exports):(.*)$`)
	headerItemPattern      = regexp.MustCompile(`^\s+- (.+)$`)
	testFunctionPattern    = regexp.MustCompile(`^(Test|Benchmark|Fuzz|Example)`)
	requiredHeaderSections = []string{"File", "Author", "Purpose", "Imports", "Exports"}
)

// styleProblem is one rule violation found in one file.
// Author: TASK-4
type styleProblem struct {
	// location is "path:line:column" of the offending code.
	location string
	// ruleName is the short name of the broken rule, as used in CONTRIBUTING.md.
	ruleName string
	// message explains what is wrong and what is expected.
	message string
}

// String formats the problem the way compilers do, so editors can jump to it.
// Author: TASK-4
// Time: O(n) in the length of the message.
// Space: O(n) for the formatted string.
// Syscalls: none
func (problemToFormat styleProblem) String() string {
	return fmt.Sprintf("%s: %s: %s", problemToFormat.location, problemToFormat.ruleName, problemToFormat.message)
}

// main runs the checker on the current directory and exits with status 1
// when any rule is broken, or 2 when the checker itself fails.
// Author: TASK-4
// Time: O(total bytes of all checked files).
// Space: O(size of the largest checked file plus the number of problems).
// Syscalls: openat, read, getdents64, fstat, write, close, exit_group
func main() {
	foundProblems, checkerError := checkRepository(".")
	if checkerError != nil {
		fmt.Fprintf(os.Stderr, "stylecheck: %v\n", checkerError)
		os.Exit(2)
	}
	for _, problemToPrint := range foundProblems {
		fmt.Println(problemToPrint.String())
	}
	if len(foundProblems) > 0 {
		fmt.Fprintf(os.Stderr, "stylecheck: %d problem(s); see CONTRIBUTING.md\n", len(foundProblems))
		os.Exit(1)
	}
}

// checkRepository walks repositoryRoot, skips exempt paths and returns every
// problem found in the remaining files, sorted by location.
// Author: TASK-4
// Time: O(total bytes of all checked files).
// Space: O(size of the largest checked file plus the number of problems).
// Syscalls: openat, read, getdents64, fstat, close
func checkRepository(repositoryRoot string) ([]styleProblem, error) {
	exemptEntries, loadError := loadExemptList(filepath.Join(repositoryRoot, exemptListFileName))
	if loadError != nil {
		return nil, loadError
	}
	checkedFilePaths, collectError := collectCheckedFiles(repositoryRoot, exemptEntries)
	if collectError != nil {
		return nil, collectError
	}
	var allProblems []styleProblem
	for _, relativeFilePath := range checkedFilePaths {
		fileContent, readError := os.ReadFile(filepath.Join(repositoryRoot, relativeFilePath))
		if readError != nil {
			return nil, readError
		}
		allProblems = append(allProblems, checkFileContent(relativeFilePath, fileContent)...)
	}
	sort.SliceStable(allProblems, func(leftIndex, rightIndex int) bool {
		return allProblems[leftIndex].location < allProblems[rightIndex].location
	})
	return allProblems, nil
}

// loadExemptList reads the exempt list file; blank lines and lines starting
// with "#" are ignored. A missing file means nothing is exempt.
// Author: TASK-4
// Time: O(n) in the size of the list file.
// Space: O(n) for the returned entries.
// Syscalls: openat, fstat, read, close
func loadExemptList(exemptListPath string) ([]string, error) {
	exemptListContent, readError := os.ReadFile(exemptListPath)
	if errors.Is(readError, fs.ErrNotExist) {
		return nil, nil
	}
	if readError != nil {
		return nil, readError
	}
	var exemptEntries []string
	for _, exemptLine := range strings.Split(string(exemptListContent), "\n") {
		trimmedLine := strings.TrimSpace(exemptLine)
		if trimmedLine != "" && !strings.HasPrefix(trimmedLine, "#") {
			exemptEntries = append(exemptEntries, trimmedLine)
		}
	}
	return exemptEntries, nil
}

// isExemptPath reports whether relativeFilePath matches an exempt entry:
// either exactly, or under an entry that ends with "/".
// Author: TASK-4
// Time: O(e * p) for e entries of length up to p.
// Space: O(1).
// Syscalls: none
func isExemptPath(relativeFilePath string, exemptEntries []string) bool {
	for _, exemptEntry := range exemptEntries {
		if relativeFilePath == exemptEntry {
			return true
		}
		if strings.HasSuffix(exemptEntry, "/") && strings.HasPrefix(relativeFilePath, exemptEntry) {
			return true
		}
	}
	return false
}

// collectCheckedFiles returns the slash-separated paths, relative to
// repositoryRoot, of every regular file that is neither exempt, binary, nor
// inside a skipped directory.
// Author: TASK-4
// Time: O(f * e) for f files and e exempt entries.
// Space: O(f) for the returned paths.
// Syscalls: openat, getdents64, fstat, close
func collectCheckedFiles(repositoryRoot string, exemptEntries []string) ([]string, error) {
	var checkedFilePaths []string
	walkError := filepath.WalkDir(repositoryRoot, func(walkedPath string, directoryEntry fs.DirEntry, entryError error) error {
		if entryError != nil {
			return entryError
		}
		relativePath, relativeError := filepath.Rel(repositoryRoot, walkedPath)
		if relativeError != nil {
			return relativeError
		}
		relativePath = filepath.ToSlash(relativePath)
		if directoryEntry.IsDir() {
			if relativePath != "." && (skippedDirectoryNames[directoryEntry.Name()] || isExemptPath(relativePath+"/", exemptEntries)) {
				return filepath.SkipDir
			}
			return nil
		}
		if directoryEntry.Type().IsRegular() && !binaryFileExtensions[strings.ToLower(filepath.Ext(relativePath))] && !isExemptPath(relativePath, exemptEntries) {
			checkedFilePaths = append(checkedFilePaths, relativePath)
		}
		return nil
	})
	return checkedFilePaths, walkError
}

// checkFileContent runs the ASCII rule on any file and the Go rules on
// files ending in ".go".
// Author: TASK-4
// Time: O(n) in the size of the file, plus parsing for Go files.
// Space: O(n) for the Go syntax tree.
// Syscalls: none
func checkFileContent(relativeFilePath string, fileContent []byte) []styleProblem {
	foundProblems := checkASCIIOnly(relativeFilePath, fileContent)
	if strings.HasSuffix(relativeFilePath, ".go") {
		foundProblems = append(foundProblems, checkGoSource(relativeFilePath, fileContent)...)
	}
	return foundProblems
}

// checkASCIIOnly reports the first non-ASCII byte of every line.
// Author: TASK-4
// Time: O(n) in the size of the file.
// Space: O(k) for k reported lines.
// Syscalls: none
func checkASCIIOnly(relativeFilePath string, fileContent []byte) []styleProblem {
	var foundProblems []styleProblem
	lineNumber, columnNumber, lineAlreadyReported := 1, 0, false
	for _, contentByte := range fileContent {
		columnNumber++
		if contentByte == '\n' {
			lineNumber, columnNumber, lineAlreadyReported = lineNumber+1, 0, false
			continue
		}
		if contentByte > 0x7F && !lineAlreadyReported {
			foundProblems = append(foundProblems, styleProblem{
				location: fmt.Sprintf("%s:%d:%d", relativeFilePath, lineNumber, columnNumber),
				ruleName: "ascii-only",
				message:  "non-ASCII byte; write English ASCII text, use \\u escapes in strings, or move the text to testdata/",
			})
			lineAlreadyReported = true
		}
	}
	return foundProblems
}

// checkGoSource parses one Go file and runs every Go-specific rule on it.
// Author: TASK-4
// Time: O(n) in the size of the source.
// Space: O(n) for the syntax tree.
// Syscalls: none
func checkGoSource(relativeFilePath string, sourceCode []byte) []styleProblem {
	fileSet := token.NewFileSet()
	parsedFile, parseError := parser.ParseFile(fileSet, relativeFilePath, sourceCode, parser.ParseComments)
	if parseError != nil {
		return []styleProblem{{location: relativeFilePath + ":1:1", ruleName: "parse", message: parseError.Error()}}
	}
	isTestFile := strings.HasSuffix(relativeFilePath, "_test.go")
	foundProblems := checkFileHeader(fileSet, parsedFile, relativeFilePath, isTestFile)
	foundProblems = append(foundProblems, checkFunctionDocs(fileSet, parsedFile, isTestFile)...)
	foundProblems = append(foundProblems, checkDeclarationDocs(fileSet, parsedFile)...)
	return append(foundProblems, checkNoCommentsInBodies(fileSet, parsedFile)...)
}

// problemAt builds a styleProblem located at sourcePosition.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: none
func problemAt(fileSet *token.FileSet, sourcePosition token.Pos, ruleName, message string) styleProblem {
	resolvedPosition := fileSet.Position(sourcePosition)
	return styleProblem{
		location: fmt.Sprintf("%s:%d:%d", resolvedPosition.Filename, resolvedPosition.Line, resolvedPosition.Column),
		ruleName: ruleName,
		message:  message,
	}
}

// checkFileHeader verifies that the file starts with the header comment and
// that its Imports and Exports sections match the code exactly.
// Author: TASK-4
// Time: O(n) in the size of the header plus the number of declarations.
// Space: O(d) for d imports and exported names.
// Syscalls: none
func checkFileHeader(fileSet *token.FileSet, parsedFile *ast.File, relativeFilePath string, isTestFile bool) []styleProblem {
	if len(parsedFile.Comments) == 0 || fileSet.Position(parsedFile.Comments[0].Pos()).Line != 1 || parsedFile.Comments[0] == parsedFile.Doc {
		return []styleProblem{problemAt(fileSet, parsedFile.Package, "file-header",
			"file must start on line 1 with the header comment (File, Author, Purpose, Imports, Exports), followed by a blank line")}
	}
	headerComment := parsedFile.Comments[0]
	labelValues, sectionItems := parseHeaderSections(headerComment.Text())
	var foundProblems []styleProblem
	for _, requiredSection := range requiredHeaderSections {
		if _, sectionPresent := labelValues[requiredSection]; !sectionPresent {
			foundProblems = append(foundProblems, problemAt(fileSet, headerComment.Pos(), "file-header", "header is missing the \""+requiredSection+":\" line"))
		}
	}
	if fileLabel, filePresent := labelValues["File"]; filePresent && fileLabel != relativeFilePath {
		foundProblems = append(foundProblems, problemAt(fileSet, headerComment.Pos(), "file-header", "\"File:\" must be "+relativeFilePath))
	}
	if authorLabel, authorPresent := labelValues["Author"]; authorPresent && !authorLinePattern.MatchString("Author: "+authorLabel) {
		foundProblems = append(foundProblems, problemAt(fileSet, headerComment.Pos(), "file-header", "\"Author:\" must look like \"TASK-4\" or \"TASK-1, TASK-2\""))
	}
	if purposeLabel, purposePresent := labelValues["Purpose"]; purposePresent && purposeLabel == "" {
		foundProblems = append(foundProblems, problemAt(fileSet, headerComment.Pos(), "file-header", "\"Purpose:\" must not be empty"))
	}
	foundProblems = append(foundProblems, compareListedNames(fileSet, headerComment.Pos(), "Imports", collectImportPaths(parsedFile), sectionItems["Imports"])...)
	return append(foundProblems, compareListedNames(fileSet, headerComment.Pos(), "Exports", collectExportedNames(parsedFile, isTestFile), sectionItems["Exports"])...)
}

// parseHeaderSections splits header text into label values (the text after
// "Label:", continuation lines joined) and list items ("- name: reason",
// keeping only the name) under each label.
// Author: TASK-4
// Time: O(n) in the size of the header text.
// Space: O(n) for the returned maps.
// Syscalls: none
func parseHeaderSections(headerText string) (map[string]string, map[string][]string) {
	labelValues := map[string]string{}
	sectionItems := map[string][]string{}
	currentLabel := ""
	for _, headerLine := range strings.Split(headerText, "\n") {
		if labelMatch := headerLabelPattern.FindStringSubmatch(headerLine); labelMatch != nil {
			currentLabel = labelMatch[1]
			labelValues[currentLabel] = strings.TrimSpace(labelMatch[2])
			continue
		}
		if currentLabel == "" {
			continue
		}
		if itemMatch := headerItemPattern.FindStringSubmatch(headerLine); itemMatch != nil {
			itemName, _, _ := strings.Cut(itemMatch[1], ":")
			sectionItems[currentLabel] = append(sectionItems[currentLabel], strings.TrimSpace(itemName))
			continue
		}
		if trimmedLine := strings.TrimSpace(headerLine); trimmedLine != "" {
			labelValues[currentLabel] = strings.TrimSpace(labelValues[currentLabel] + " " + trimmedLine)
		}
	}
	return labelValues, sectionItems
}

// collectImportPaths returns the unquoted import paths of the file.
// Author: TASK-4
// Time: O(i) for i imports.
// Space: O(i).
// Syscalls: none
func collectImportPaths(parsedFile *ast.File) []string {
	var importPaths []string
	for _, importSpec := range parsedFile.Imports {
		importPaths = append(importPaths, strings.Trim(importSpec.Path.Value, "\"`"))
	}
	return importPaths
}

// collectExportedNames returns the exported top-level names of the file:
// functions, types, variables, constants, and methods of exported types as
// "Type.Method". Test, Benchmark, Fuzz and Example functions in test files are left out.
// Author: TASK-4
// Time: O(d) for d declarations.
// Space: O(d).
// Syscalls: none
func collectExportedNames(parsedFile *ast.File, isTestFile bool) []string {
	var exportedNames []string
	for _, topLevelDeclaration := range parsedFile.Decls {
		switch typedDeclaration := topLevelDeclaration.(type) {
		case *ast.FuncDecl:
			if !typedDeclaration.Name.IsExported() {
				continue
			}
			if typedDeclaration.Recv == nil {
				if !isTestFile || !testFunctionPattern.MatchString(typedDeclaration.Name.Name) {
					exportedNames = append(exportedNames, typedDeclaration.Name.Name)
				}
				continue
			}
			if receiverName := receiverTypeName(typedDeclaration.Recv); ast.IsExported(receiverName) {
				exportedNames = append(exportedNames, receiverName+"."+typedDeclaration.Name.Name)
			}
		case *ast.GenDecl:
			exportedNames = append(exportedNames, exportedSpecNames(typedDeclaration)...)
		}
	}
	return exportedNames
}

// exportedSpecNames returns the exported names declared by one type, var or
// const declaration.
// Author: TASK-4
// Time: O(s) for s names in the declaration.
// Space: O(s).
// Syscalls: none
func exportedSpecNames(genericDeclaration *ast.GenDecl) []string {
	var exportedNames []string
	for _, declarationSpec := range genericDeclaration.Specs {
		switch typedSpec := declarationSpec.(type) {
		case *ast.TypeSpec:
			if typedSpec.Name.IsExported() {
				exportedNames = append(exportedNames, typedSpec.Name.Name)
			}
		case *ast.ValueSpec:
			for _, valueName := range typedSpec.Names {
				if valueName.IsExported() {
					exportedNames = append(exportedNames, valueName.Name)
				}
			}
		}
	}
	return exportedNames
}

// receiverTypeName returns the bare type name of a method receiver, without
// pointer stars or type parameters, or an empty string when the parser
// recovered from a receiver list with no fields.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: none
func receiverTypeName(receiverList *ast.FieldList) string {
	if len(receiverList.List) == 0 {
		return ""
	}
	receiverExpression := receiverList.List[0].Type
	for {
		switch typedExpression := receiverExpression.(type) {
		case *ast.StarExpr:
			receiverExpression = typedExpression.X
		case *ast.IndexExpr:
			receiverExpression = typedExpression.X
		case *ast.IndexListExpr:
			receiverExpression = typedExpression.X
		case *ast.Ident:
			return typedExpression.Name
		default:
			return "?"
		}
	}
}

// compareListedNames reports names present in the code but missing from a
// header section, and names listed in the section that the code lacks.
// A section containing only "- none" lists nothing.
// Author: TASK-4
// Time: O(a + b) for a declared and b listed names.
// Space: O(a + b).
// Syscalls: none
func compareListedNames(fileSet *token.FileSet, headerPosition token.Pos, sectionName string, declaredNames, listedNames []string) []styleProblem {
	if len(listedNames) == 1 && listedNames[0] == "none" {
		listedNames = nil
	}
	listedSet := map[string]bool{}
	for _, listedName := range listedNames {
		listedSet[listedName] = true
	}
	declaredSet := map[string]bool{}
	var foundProblems []styleProblem
	for _, declaredName := range declaredNames {
		declaredSet[declaredName] = true
		if !listedSet[declaredName] {
			foundProblems = append(foundProblems, problemAt(fileSet, headerPosition, "file-header",
				fmt.Sprintf("%q is missing from the %s section", declaredName, sectionName)))
		}
	}
	for _, listedName := range listedNames {
		if !declaredSet[listedName] {
			foundProblems = append(foundProblems, problemAt(fileSet, headerPosition, "file-header",
				fmt.Sprintf("%s section lists %q, which the file does not have", sectionName, listedName)))
		}
	}
	return foundProblems
}

// checkFunctionDocs requires a doc comment on every function and method that
// starts with its name and carries the Author, Time, Space and Syscalls
// labels. Test, Benchmark, Fuzz and Example functions need only Author.
// Author: TASK-4
// Time: O(n) in the total size of all doc comments.
// Space: O(k) for k reported problems.
// Syscalls: none
func checkFunctionDocs(fileSet *token.FileSet, parsedFile *ast.File, isTestFile bool) []styleProblem {
	var foundProblems []styleProblem
	for _, topLevelDeclaration := range parsedFile.Decls {
		functionDeclaration, isFunction := topLevelDeclaration.(*ast.FuncDecl)
		if !isFunction {
			continue
		}
		functionName := functionDeclaration.Name.Name
		isTestRunnerFunction := isTestFile && functionDeclaration.Recv == nil && testFunctionPattern.MatchString(functionName)
		requiredLabels := map[string]*regexp.Regexp{"Author": authorLinePattern}
		if !isTestRunnerFunction {
			requiredLabels["Time"], requiredLabels["Space"], requiredLabels["Syscalls"] = timeLinePattern, spaceLinePattern, syscallsLinePattern
		}
		foundProblems = append(foundProblems, checkDocComment(fileSet, functionDeclaration.Name.Pos(), functionDeclaration.Doc, functionName, requiredLabels)...)
	}
	return foundProblems
}

// checkDocComment checks one doc comment: present, first word equal to
// declaredName, and one line matching each required label pattern.
// Author: TASK-4
// Time: O(n) in the size of the comment.
// Space: O(1) apart from reported problems.
// Syscalls: none
func checkDocComment(fileSet *token.FileSet, namePosition token.Pos, docComment *ast.CommentGroup, declaredName string, requiredLabels map[string]*regexp.Regexp) []styleProblem {
	if docComment == nil {
		return []styleProblem{problemAt(fileSet, namePosition, "doc-comment", declaredName+" has no doc comment")}
	}
	docText := docComment.Text()
	var foundProblems []styleProblem
	if docWords := strings.Fields(docText); len(docWords) == 0 || docWords[0] != declaredName {
		foundProblems = append(foundProblems, problemAt(fileSet, namePosition, "doc-comment", "doc comment must start with \""+declaredName+" \""))
	}
	labelNames := make([]string, 0, len(requiredLabels))
	for labelName := range requiredLabels {
		labelNames = append(labelNames, labelName)
	}
	sort.Strings(labelNames)
	for _, labelName := range labelNames {
		if !anyLineMatches(docText, requiredLabels[labelName]) {
			foundProblems = append(foundProblems, problemAt(fileSet, namePosition, "doc-comment",
				fmt.Sprintf("doc comment of %s needs a valid %q line (see CONTRIBUTING.md)", declaredName, labelName+":")))
		}
	}
	return foundProblems
}

// anyLineMatches reports whether any line of text matches linePattern.
// Author: TASK-4
// Time: O(n) in the size of the text.
// Space: O(n) for the split lines.
// Syscalls: none
func anyLineMatches(text string, linePattern *regexp.Regexp) bool {
	for _, textLine := range strings.Split(text, "\n") {
		if linePattern.MatchString(strings.TrimSpace(textLine)) {
			return true
		}
	}
	return false
}

// checkDeclarationDocs requires doc comments on every top-level type, var
// and const declaration, an Author line on types, and a doc comment on every
// struct field and interface method of top-level types.
// Author: TASK-4
// Time: O(d) for d declared names and fields.
// Space: O(k) for k reported problems.
// Syscalls: none
func checkDeclarationDocs(fileSet *token.FileSet, parsedFile *ast.File) []styleProblem {
	var foundProblems []styleProblem
	for _, topLevelDeclaration := range parsedFile.Decls {
		genericDeclaration, isGeneric := topLevelDeclaration.(*ast.GenDecl)
		if !isGeneric || genericDeclaration.Tok == token.IMPORT {
			continue
		}
		for _, declarationSpec := range genericDeclaration.Specs {
			foundProblems = append(foundProblems, checkSpecDoc(fileSet, genericDeclaration, declarationSpec)...)
		}
	}
	return foundProblems
}

// checkSpecDoc checks the doc comment of one spec, falling back to the doc
// comment of its declaration group, and the members of struct and
// interface types.
// Author: TASK-4
// Time: O(m) for m members of the type.
// Space: O(k) for k reported problems.
// Syscalls: none
func checkSpecDoc(fileSet *token.FileSet, genericDeclaration *ast.GenDecl, declarationSpec ast.Spec) []styleProblem {
	switch typedSpec := declarationSpec.(type) {
	case *ast.TypeSpec:
		specDoc := typedSpec.Doc
		if specDoc == nil && len(genericDeclaration.Specs) == 1 {
			specDoc = genericDeclaration.Doc
		}
		foundProblems := checkDocComment(fileSet, typedSpec.Name.Pos(), specDoc, typedSpec.Name.Name, map[string]*regexp.Regexp{"Author": authorLinePattern})
		return append(foundProblems, checkTypeMembers(fileSet, typedSpec.Name.Name, typedSpec.Type)...)
	case *ast.ValueSpec:
		if typedSpec.Doc == nil && genericDeclaration.Doc == nil {
			return []styleProblem{problemAt(fileSet, typedSpec.Pos(), "doc-comment", typedSpec.Names[0].Name+" has no doc comment (on itself or on its var/const group)")}
		}
	}
	return nil
}

// checkTypeMembers requires a doc comment (on the line above) for every
// field of a struct type and every method of an interface type, including
// nested anonymous structs.
// Author: TASK-4
// Time: O(m) for m members.
// Space: O(k) for k reported problems.
// Syscalls: none
func checkTypeMembers(fileSet *token.FileSet, typeName string, typeExpression ast.Expr) []styleProblem {
	var foundProblems []styleProblem
	ast.Inspect(typeExpression, func(visitedNode ast.Node) bool {
		var memberList *ast.FieldList
		memberKind := ""
		switch typedNode := visitedNode.(type) {
		case *ast.StructType:
			memberList, memberKind = typedNode.Fields, "field"
		case *ast.InterfaceType:
			memberList, memberKind = typedNode.Methods, "method"
		default:
			return true
		}
		for _, typeMember := range memberList.List {
			if typeMember.Doc == nil {
				foundProblems = append(foundProblems, problemAt(fileSet, typeMember.Pos(), "doc-comment",
					fmt.Sprintf("every %s of %s needs its own doc comment on the line above", memberKind, typeName)))
			}
		}
		return true
	})
	return foundProblems
}

// checkNoCommentsInBodies reports every comment that sits inside the body of
// a function, method or function literal.
// Author: TASK-4
// Time: O(c * b) for c comments and b function bodies.
// Space: O(b) for the collected body ranges.
// Syscalls: none
func checkNoCommentsInBodies(fileSet *token.FileSet, parsedFile *ast.File) []styleProblem {
	var functionBodies []*ast.BlockStmt
	ast.Inspect(parsedFile, func(visitedNode ast.Node) bool {
		switch typedNode := visitedNode.(type) {
		case *ast.FuncDecl:
			if typedNode.Body != nil {
				functionBodies = append(functionBodies, typedNode.Body)
			}
		case *ast.FuncLit:
			functionBodies = append(functionBodies, typedNode.Body)
		}
		return true
	})
	var foundProblems []styleProblem
	for _, commentGroup := range parsedFile.Comments {
		for _, functionBody := range functionBodies {
			if commentGroup.Pos() > functionBody.Lbrace && commentGroup.End() < functionBody.Rbrace {
				foundProblems = append(foundProblems, problemAt(fileSet, commentGroup.Pos(), "no-body-comments",
					"comments are not allowed inside function bodies; explain the code in the doc comment instead"))
				break
			}
		}
	}
	return foundProblems
}
