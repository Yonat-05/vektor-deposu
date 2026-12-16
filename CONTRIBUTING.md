# Contributing

These are the team rules for this fork of the Distributed Vector Store
assignment. Every rule is checked by a machine where possible; this file explains
each one, why it exists, and how to satisfy it. If a rule and the assignment
text (`odev/ODEV-METNI.md`) ever disagree, the assignment wins: open a pull
request that fixes this file.

Quick start for a fresh clone:

```bash
make hooks   # once: install the pre-commit hook
make help    # list every check
make check   # run before every push: fmt-check + lint + style + test
```

## Contents

1. [Team roles](#1-team-roles)
2. [Which files the rules cover](#2-which-files-the-rules-cover)
3. [Language and characters](#3-language-and-characters)
4. [Names](#4-names)
5. [File header](#5-file-header)
6. [Doc comments](#6-doc-comments)
7. [No comments inside function bodies](#7-no-comments-inside-function-bodies)
8. [Authorship](#8-authorship)
9. [Formatting](#9-formatting)
10. [Linters](#10-linters)
11. [Tests, fuzzing, benchmarks, smoke test](#11-tests-fuzzing-benchmarks-smoke-test)
12. [Continuous integration](#12-continuous-integration)
13. [Branches, commits and pull requests](#13-branches-commits-and-pull-requests)
14. [Keeping up with the template](#14-keeping-up-with-the-template)
15. [Settings for the repository owner](#15-settings-for-the-repository-owner)
16. [Rule summary](#16-rule-summary)

---

## 1. Team roles

Members are named by task, not by person: `TASK-1` to `TASK-4`, following the
four-person split in section 10.2 (Table 11) of the assignment. These names are
used in `Author:` lines, pull request titles and branch names.

| Name | Responsibility | Code | Grade parts | Tests and measurements |
|---|---|---|---|---|
| TASK-1 | Task A: writing and recovery | `DiskDepo`: file formats, write order, fsync, idempotent save, CRC check, ftruncate recovery, `Getir` | A1, A2 | T3 (node side), M2 |
| TASK-2 | Task A: search | `DiskDepo`: mmap search, growing the mapping, `Ara` concurrent with `Kaydet`; loader for 1,000,000 records | A3 | T5, M1 |
| TASK-3 | Task B: distribution and query | `ShardYerlesim`: shard map, R copies, parallel `Kaydet` with backup node, balance, GET replica fallback, scatter-gather ASK, timeouts | B1, B3 | T1 and balance calculation, M4 (bonus) |
| TASK-4 | Task B: catalog and tests | `katalog.log` (fsync, concurrent same-id ADD, coordinator recovery), `scripts/cokme-testi.sh`, multi-machine setup, CI and tooling | B2, C | T2, T4, M3 |

Shared work (all members): README sections for your own part, the lab demo
(T6), code review, and bonuses for whoever finishes early.

Planned file ownership:

| File | Owner |
|---|---|
| `dugum/disk.go` | TASK-1 (writing, recovery, `Getir`) and TASK-2 (`Ara`, mmap) |
| `cmd/<million-record loader>/` | TASK-2 |
| `koordinator/shard_placement.go` (new; `ShardYerlesim` moves here) | TASK-3 |
| `koordinator/catalog.go` (new) | TASK-4 |
| `scripts/cokme-testi.sh` | TASK-4 |
| `tools/`, `.github/`, `Makefile`, `.golangci.yml`, this file | TASK-4 |

## 2. Which files the rules cover

The course template is the teacher's code. We do not reformat it, rename it or
rewrite its comments: it would create huge diffs, conflict with the teacher's
announced updates, and change code the defense asks about.

- `.style-exempt` lists every template path. The style checker skips them.
- `.golangci.yml` repeats the Go entries of that list under
  `exclusions.paths`, so the formatters and linters skip them too. **Keep the
  two lists in sync.**
- Every other file (everything the team creates) must follow all rules.

**Taking over a template file.** Some template files are stubs that we must
fill in, for example `dugum/disk.go` and `scripts/cokme-testi.sh`. In the pull
request where you start working on one:

1. delete its line from `.style-exempt` and from `.golangci.yml`,
2. replace its Turkish comments with English ones and add the header (section 5),
3. make it pass `make check`.

`koordinator/yerlesim.go` stays a template file, because it also defines the
`Yerlesim` interface and the error values. TASK-3 moves the `ShardYerlesim`
stub (type and `YeniShardYerlesim`) out of it into
`koordinator/shard_placement.go` and implements it there.

## 3. Language and characters

- **English only** for every identifier we choose, every comment, every log
  and error message we add, and every document we write.
- **ASCII only**: every byte of a team file must be below 0x80. This also
  catches accidental Turkish letters (`i` without dot, `s` and `g` with marks),
  smart quotes, em dashes and arrows. Checked by `make style` (rule
  `ascii-only`).
- **Non-ASCII data in tests** (for example sentences from the tale): either
  put it in a file under a `testdata/` directory (never checked), or write it
  with escapes in Go strings: `"\u00e7"`.
- **Names fixed by the template stay Turkish.** The teacher's code calls them,
  so renaming breaks the build and the grading scripts:

  | Where | Fixed names |
  |---|---|
  | `dugum.Depo` interface | `Kaydet`, `Getir`, `Ara`, `Sayi`, `Kapat` |
  | `dugum/disk.go` | `DiskDepo`, `AcDiskDepo` |
  | `koordinator.Yerlesim` interface | `Ekle`, `Getir`, `Sor`, `Toplam` |
  | `koordinator` Task B | `ShardYerlesim`, `YeniShardYerlesim` |
  | Template types we use | `Kume`, `Uye`, `vektor.Sonuc`, `kumepb.*`, the `Err...` values |
  | Client protocol replies | `OK`, `ERROR VAR`, `NOT_FOUND`, `RESULTS`, ... (all ASCII) |

  Everything around them (parameters, fields, helpers, new types) is English.
- Turkish words without special letters (for example `kayit`) pass the ASCII
  check, so "English" is enforced by review: reviewers reject them.

## 4. Names

Go's naming conventions apply (`MixedCaps`, no underscores, acronyms in one
case: `catalogID`, `HTTPClient`). On top of them, names must explain
themselves without a comment:

- Use full words: `catalogFile`, `replicaNodeIDs`, `recordOffset`, not `f`,
  `ids`, `off`.
- Receivers are words too: `func (catalog *Catalog) Append(...)`, not `c`.
- Allowed short names everywhere: `err`, `ctx`, `id`, and `t`, `b`, `f` for
  `*testing.T`, `*testing.B`, `*testing.F`.
- Any other name shorter than 4 characters is allowed only if every use is
  within 3 lines of its declaration (for example a tiny loop index).

Checked by `varnamelen` (receivers, return values and type parameters
included), `revive` (`var-naming`, `receiver-naming`, `error-naming`) and
`misspell` (US English). Review catches unclear long names.

## 5. File header

Every team file starts on line 1 with a header comment, followed by a blank
line (so it does not become the package documentation). Go files must use
exactly these labels; `make style` checks them (rule `file-header`):

```go
// File: koordinator/catalog.go
// Author: TASK-4
// Purpose: The coordinator's durable record catalog. Every record that got
//   OK is appended to katalog.log and fsynced before the client sees OK.
//   On start the file is scanned, a torn last record is truncated, and the
//   in-memory index id -> replica nodes is rebuilt.
// Imports:
//   - fmt: Errorf for wrapped errors
//   - os: OpenFile, File.Write, File.Sync, File.Truncate
//   - sync: Mutex guarding the index and the pending set
// Exports:
//   - Catalog
//   - Catalog.Append
//   - OpenCatalog

package koordinator
```

| Label | Rule |
|---|---|
| `File:` | the file's path from the repository root, with `/` |
| `Author:` | `TASK-n`, or several: `TASK-1, TASK-2` (section 8) |
| `Purpose:` | not empty; continuation lines are indented |
| `Imports:` | one `- path: why it is used` item per import, **exactly** the imports of the file; `- none` if there are none |
| `Exports:` | one item per exported name: functions, types, variables, constants, and methods of exported types as `Type.Method`; `- none` if there are none |

The checker compares `Imports` and `Exports` with the code, both ways, so the
header cannot go stale: adding an import or an exported function without
updating the header fails CI. In `_test.go` files, `Test`, `Benchmark`, `Fuzz`
and `Example` functions are not listed in `Exports`.

Shell scripts, YAML and other text files start with the same `File`,
`Author` and `Purpose` lines as comments. Only the ASCII rule is checked
automatically for them.

## 6. Doc comments

Go has no Doxygen; its equivalent is the **doc comment**: a `//` comment on
the lines directly above a declaration, starting with the declared name.
`go doc` and editors show it. Go style does not use `@param` tags, so we use
the labeled lines below. Checked by `make style` (rule `doc-comment`) and
`revive` (`exported`).

**Every function and method**, exported or not:

```go
// Append writes one catalog record for id and fsyncs the file before
// returning, so a later kill -9 cannot lose it. It returns ErrVar when id is
// already in the catalog.
// Author: TASK-4
// Time: O(r) for r replica node IDs, plus one fsync (about 1 ms on disk).
// Space: O(r) for the encoded record.
// Syscalls: write, fsync
func (catalog *Catalog) Append(id uint64, replicaNodeIDs []uint32) error {
```

| Line | Rule |
|---|---|
| first word | the function or method name |
| `Author:` | as in the file header |
| `Time:` | `O(...)` time complexity; say what the variables mean and mention I/O costs such as fsync |
| `Space:` | `O(...)` extra memory |
| `Syscalls:` | the syscalls this function itself causes, as named in `strace`; `none` if it makes none |

`Syscalls:` lists only what the function's own code triggers (`os.File.Sync`
is `fsync`, `File.ReadAt` is `pread64`, `File.Write` is `write`). Calls made
by the Go runtime on its own (`futex`, `mmap` for the heap, `epoll_pwait`)
are not listed. Verify the list at least once with
`strace -f -e trace=... -p <pid>`; the defense asks to point at these calls.

**Test, Benchmark, Fuzz and Example functions** need the name and `Author:`
only.

**Types** need the name and `Author:`. **Every struct field** and **every
interface method** needs its own doc comment on the line(s) above it:

```go
// Catalog is the durable list of every record that got OK.
// Author: TASK-4
type Catalog struct {
	// catalogFile is katalog.log, opened with O_APPEND.
	catalogFile *os.File
	// replicaNodesByID maps a record id to the nodes holding its copies.
	replicaNodesByID map[uint64][]uint32
}
```

**Top-level variables and constants** need a doc comment, either on each one
or on their `var (...)` / `const (...)` group.

## 7. No comments inside function bodies

No comments of any kind between a function's `{` and `}` (function literals
included). Checked by `make style` (rule `no-body-comments`).

- Explain *what* and *why* in the doc comment, including the order of steps
  when it matters ("metin.dat is fsynced before vektor.dat is written,
  because ...").
- Make the code say the rest: long names, small functions. If a block needs a
  comment, extract it into a function whose name and doc comment explain it.
- `//go:` directives and `//nolint` are not allowed inside bodies either.
  Disabling a linter at all needs a written reason (`nolintlint`) and a
  reviewer's approval.

## 8. Authorship

- `Author:` names the task (or tasks) that wrote the code: `TASK-n`.
- When you make a substantial change to someone else's function, add your
  task: `Author: TASK-1, TASK-4`. Fixing a typo or a name is not substantial.
- The assignment grades each member on their own part (section 11.2), so
  these lines must be true. `git blame` is the line-by-line record; the
  `Author:` lines are the readable summary for the grader.
- Commit messages are written by the member who made the change.

## 9. Formatting

The formatter is the law; nobody formats by hand or argues about layout.

- **gofumpt**: a stricter superset of `gofmt` (grouped parameters, no naked
  returns, consistent blank lines). Output is still valid `gofmt` style.
- **goimports**: sorts imports into groups: standard library, third party,
  then this module (`vektordeposu/...`).

Both run through golangci-lint at a pinned version, so every member gets
byte-identical output:

```bash
make fmt         # rewrite your files
make fmt-check   # what CI and the hook run: fails if anything would change
```

Three layers make sure unformatted code never reaches `main`:

1. the pre-commit hook (`make hooks`) refuses the commit,
2. the `format` CI job fails the pull request,
3. branch protection (section 15) blocks merging a failing pull request.

Editor setup: point your Go extension's formatter to `gofumpt` with
`goimports`, or simply run `make fmt` before committing.

## 10. Linters

`make lint` runs golangci-lint with `.golangci.yml`:

| Linter | Catches |
|---|---|
| standard set (`govet`, `staticcheck`, `errcheck`, `ineffassign`, `unused`) | real bugs: unchecked errors, dead code, suspicious constructs |
| `revive` | missing doc comments on exported names, naming rules, error strings |
| `varnamelen` | names too short for how far they are used (section 4) |
| `misspell` | spelling mistakes, US English |
| `errorlint` | comparing errors with `==` instead of `errors.Is` / `errors.As` |
| `gocritic` | style and performance mistakes |
| `nolintlint` | `//nolint` without a specific linter and a reason |

`make style` runs `tools/stylecheck`, our own checker for the rules
golangci-lint does not know: ASCII, file header, doc comment labels, member
docs, and no comments in bodies.

## 11. Tests, fuzzing, benchmarks, smoke test

| Kind | Required for | Command |
|---|---|---|
| Unit test | every function with logic: a branch, a loop, parsing, I/O. At least one case that passes and one that must fail | `make test` |
| Race detector | always on in `make test` | (included) |
| Fuzz test | every parser and every recovery routine: `metin.dat` / `vektor.dat` recovery, catalog loading, protocol parsing | `make fuzz` |
| Benchmark | hot paths: `Ara`, `Kaydet`, catalog append, `Sor` merging | `make bench` |
| Smoke test | the whole cluster still starts and answers | `make smoke` |
| Crash tests | T2 and T3 of the assignment | `bash scripts/cokme-testi.sh` |

Notes:

- **Race detector.** `go test -race` finds two goroutines touching the same
  memory without a lock, which is the most likely bug in `Ara` running next
  to `Kaydet` and in concurrent ADDs. It also turns on `checkptr`, which checks
  `unsafe.Pointer` conversions such as viewing mmapped bytes as `[]float32`.
- **Why no AddressSanitizer.** Go is memory-safe outside `unsafe`, and Go's
  `-asan` mode only adds value for cgo code, which we do not have; it needs
  cgo and clang. `-race` with `checkptr` covers our `unsafe` use.
- **Fuzzing.** Go's built-in fuzzer (`func FuzzXxx(f *testing.F)`) feeds random
  inputs; the target must never panic and must keep its invariants (for
  recovery: the result is a valid prefix of the input). When a fuzz run
  fails, Go saves the input under the package's `testdata/fuzz/`. Commit that
  file together with the fix: it then runs as a normal test forever.
- **Benchmarks** run once (`-benchtime=1x`) in the `test` job only to prove
  they still work. The `bench` job measures them (`make bench-report`) and
  shows the numbers in the run's summary page; they come from a shared
  runner, so compare them only roughly. Real measurements (M1 to M5) follow
  the assignment's rules: at least 3 runs, machine details, and an
  interpretation.
- **Smoke test** (`tools/smoke-test.sh`): starts 1 coordinator and 3 nodes
  without Docker, loads the sample tale, checks `GET`, `ASK`, `STATS`, then
  kills a node with `kill -9` and waits for it to be marked `OLU`. Run it with
  `STORE=disk` once `DiskDepo` works. It needs OpenBSD netcat (`nc -N`); on
  Arch: `openbsd-netcat`, on Debian/Ubuntu: `netcat-openbsd`. `SMOKE_CLEAN=1`
  deletes local cluster data first.
- Tests use `sahte-embedder` (deterministic), like the grading tests.

## 12. Continuous integration

`.github/workflows/ci.yml` runs on every pull request and every push to
`main`. Each job is one Makefile target, so a red job is reproduced locally
with the same command.

| Job | Command | Fails when |
|---|---|---|
| `format` | `make fmt-check` | a team file is not formatted |
| `lint` | `make lint`, `make style` | a linter or a repository rule fails |
| `test` | `make test`, `make bench` | a test fails, a race is found, a benchmark breaks |
| `bench` | `make bench-report` | a benchmark fails; the numbers appear in the run summary and as an artifact |
| `fuzz` | `make fuzz FUZZ_TIME=30s` | a fuzz target finds a crashing input (uploaded as an artifact) |
| `smoke` | `make smoke SMOKE_CLEAN=1` | the local cluster does not start or answer (logs uploaded) |

## 13. Branches, commits and pull requests

- Never push to `main` directly. Work on a branch: `task-<n>/<short-topic>`,
  for example `task-4/catalog-recovery`.
- Pull request title: `TASK-n: what it does`. Fill in the template.
- Every pull request needs an approving review from **another** member. This
  is required by the assignment (section 10.2).
- Merge only when all CI jobs are green.
- Keep pull requests small: one feature or one fix. Link the GitHub Projects
  card (the board is graded, part D).
- Run `make check` before pushing.
- Never commit secrets, model files, `bin/` or cluster data (`veri/dugum-*`).

## 14. Keeping up with the template

The teacher may update the template (see the change log at the end of
`odev/ODEV-METNI.md`). Pull the updates into the fork:

```bash
git remote add upstream https://github.com/Omu-Ceng-Research/vektor-deposu.git   # once
git fetch upstream
git switch -c task-4/sync-template
git merge upstream/main
```

Open a pull request for the merge like any other change. Never open a pull
request against the template repository itself.

## 15. Settings for the repository owner

Only the fork owner can change these (Settings, Branches, add a rule for `main`):

- Require a pull request before merging, with 1 approval.
- Dismiss stale approvals when new commits are pushed.
- Require status checks to pass: `format`, `lint`, `test`, `fuzz`, `smoke`.
- Require branches to be up to date before merging.
- Do not allow bypassing the rules (applies to administrators too).

Also under Settings, General, Features: enable **Issues** so the team can
discuss work next to the code.

## 16. Rule summary

| Rule | Checked by |
|---|---|
| English identifiers and comments | review (plus `misspell`) |
| ASCII-only team files | `make style` (`ascii-only`) |
| Template names stay as they are | compiler |
| Long, descriptive names | `make lint` (`varnamelen`, `revive`) and review |
| File header with exact Imports and Exports | `make style` (`file-header`) |
| Doc comment on every function, type, field and interface method | `make style` (`doc-comment`), `make lint` (`revive`) |
| Author, Time, Space, Syscalls lines | `make style` (`doc-comment`) |
| No comments inside function bodies | `make style` (`no-body-comments`) |
| Formatted with gofumpt and goimports | `make fmt-check`, pre-commit hook, CI `format` |
| Tests, race detector, fuzzing, benchmarks, smoke test | `make test`, `make fuzz`, `make bench`, `make smoke`, CI |
| Reviewed by another member, CI green | branch protection |
