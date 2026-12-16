# File: Makefile
# Author: TASK-4
# Purpose: One entry point for every check that CI runs, so "make check"
#   locally gives the same answer as the pull request checks.
#   golangci-lint is run with "go run" at a pinned version: nothing to
#   install besides Go.

GOLANGCI_LINT_VERSION ?= v2.16.0
GOLANGCI_LINT ?= go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
FUZZ_TIME ?= 30s
STORE ?= bellek

.PHONY: help fmt fmt-check lint style test bench bench-report fuzz smoke check hooks

help:
	@echo "make fmt        format all team files (gofumpt + goimports)"
	@echo "make fmt-check  fail if any team file is not formatted"
	@echo "make lint       golangci-lint (vet, staticcheck, revive, varnamelen, ...)"
	@echo "make style      repository rules from CONTRIBUTING.md (tools/stylecheck)"
	@echo "make test       unit tests with the race detector and coverage"
	@echo "make bench      run every benchmark once (smoke run, not a measurement)"
	@echo "make bench-report  measure every benchmark and save the numbers to bin/bench.txt"
	@echo "make fuzz       run every Fuzz target for FUZZ_TIME (default 30s)"
	@echo "make smoke      start a local 3-node cluster and run a smoke test (needs nc)"
	@echo "make check      fmt-check + lint + style + test (run before every push)"
	@echo "make hooks      install the git pre-commit hook (once per clone)"

fmt:
	$(GOLANGCI_LINT) fmt

fmt-check:
	$(GOLANGCI_LINT) fmt --diff

lint:
	$(GOLANGCI_LINT) run ./...

style:
	go run ./tools/stylecheck

test:
	mkdir -p bin
	go test -race -count=1 -coverprofile=bin/coverage.out ./...

bench:
	go test -run '^$$' -bench . -benchtime=1x ./...

bench-report:
	@mkdir -p bin
	@go test -run '^$$' -bench . -benchmem ./... > bin/bench.txt; status=$$?; cat bin/bench.txt; exit $$status

fuzz:
	FUZZ_TIME=$(FUZZ_TIME) bash tools/run-fuzz.sh

smoke:
	STORE=$(STORE) bash tools/smoke-test.sh

check: fmt-check lint style test

hooks:
	git config core.hooksPath .githooks
	@echo "pre-commit hook installed (.githooks/pre-commit)"
