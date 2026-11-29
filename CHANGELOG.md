# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.4.12] - 2026-11-29

### Added

- CI workflow (`.github/workflows/ci.yml`): gofmt gate, `go vet`, build, full test
  suite, and a benchmark smoke run (`-benchtime=1x`) so benchmarks stay runnable.
- Benchmark suites for `llm` (SSE scanner, message assembly, tool-block pairing),
  `compaction` (estimator, AutoCompact, MicroCompact), `noa` (boundaries, parse,
  truncate), and `memory` (relevance store, injection render) — 15 benchmarks with
  `b.ReportAllocs`, giving the repo a performance baseline for the first time.
- `llm`: 429 responses now honor a parseable `Retry-After` header (delta-seconds or
  HTTP-date, RFC 9110) when scheduling an establishment retry, clamped to the
  existing 8s backoff cap. Absent, negative, or unparseable headers fall back to the
  previous exponential ladder. A configured fixed `RetryInterval` is still respected
  for retries without a usable header.

### Changed

- `llm`: SSE scanner reuses a single event buffer across events instead of
  allocating one per event — 20% fewer allocs/op and 32% fewer bytes/op at
  unchanged latency on a 1000-event stream.

### Fixed

- `harness`: data race on `loop.toolCtx` between settlement swap and concurrent
  readers; the field is now an `atomic.Pointer` (found by `go test -race`;
  harness is green under `-race -count=5`).
- `llm`: `doStream` panicked with a nil `HTTPClient` when called with a hand-built
  `Config` (tests, embedded callers); it now falls back to `http.DefaultClient`.
- `noa`: `DefaultConfig` growth pacing was effectively constant
  (`GrowthFloor == GrowthCap == 50000`), tripping the pacing canary tests; growth
  is now 40% of the window clamped to `[10k, 50k]` with `MinGrowthFloor 2000`
  (the 200k-window unit value is unchanged at 50000). Stale pins in
  `config_test.go` updated.

## [0.4.11] - 2026-11-17

Initial baseline as inherited from upstream (`facbfad`, identical to
`BaaRai/Norma` v0.4.11). This fork carries no changes on top of it at this
point; entries above start with the first fork-only release.

[Unreleased]: https://github.com/0xKrat0s/Norma/compare/v0.4.11...HEAD
[0.4.12]: https://github.com/0xKrat0s/Norma/compare/v0.4.11...v0.4.12
[0.4.11]: https://github.com/0xKrat0s/Norma/releases/tag/v0.4.11
