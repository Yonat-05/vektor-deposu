<!-- Title: "TASK-n: what this pull request does" -->

## Task and assignment section

- Owner: TASK-
- Assignment section(s) (odev/ODEV-METNI.md):
- Closes / relates to (GitHub Projects card):

## What changed and why

## How it was tested

- [ ] `make check` passes locally (fmt-check, lint, style, test)
- [ ] New logic has unit tests; parsers and recovery code have a Fuzz target
- [ ] Hot paths have a Benchmark
- [ ] `make smoke` passes (with `STORE=disk` once DiskDepo exists)
- [ ] Crash behaviour checked with `kill -9` where relevant (paste the commands and output)

## Syscalls

<!-- For code that touches files, pipes or sockets: paste the relevant
     strace lines (strace -f -e trace=write,fsync,... -p PID) showing the
     syscalls listed in the doc comments really happen. -->

## Defense readiness

- [ ] I can explain every line of this change without notes
- [ ] Template files I took over are removed from `.style-exempt` and `.golangci.yml`
