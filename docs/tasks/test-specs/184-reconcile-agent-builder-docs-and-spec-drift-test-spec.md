# Test Spec 184: Reconcile `agent-builder` top-level documentation and spec drift through Task 183

**Linked task:** [`docs/tasks/completed/184-reconcile-agent-builder-docs-and-spec-drift.md`](../completed/184-reconcile-agent-builder-docs-and-spec-drift.md)
**Written:** 2026-10-31
**Status:** ready for implementation

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-184-01 | `README.md` reflects `memory-guard` adoption, `daemon`, `general-task`, and cloud `Completer` support. | TC-184-01 |
| REQ-184-02 | `docs/spec/SPEC.md` includes fitness functions through F-016 and updated system summary. | TC-184-02 |
| REQ-184-03 | `docs/plans/roadmap.md` records completed slices through Task 184. | TC-184-03 |
| REQ-184-04 | Full test and fitness suite passes. | TC-184-04 |

## Test cases

### TC-184-01: `README.md` accuracy check

- **Requirement:** REQ-184-01
- **Level:** L2 (`internal/cli/doc_drift_184_test.go`)
- **Step:** Read `README.md` and assert it mentions `agent-builder daemon`, `general-task`, and `memory-guard` as wired (`✅`), and does not contain `"targeted, not yet composed"` for `memory-guard`.

### TC-184-02: `docs/spec/SPEC.md` completeness check

- **Requirement:** REQ-184-02
- **Level:** L2 (`internal/cli/doc_drift_184_test.go`)
- **Step:** Read `docs/spec/SPEC.md` and assert it lists `F-015` and `F-016`.

### TC-184-03: `docs/plans/roadmap.md` completeness check

- **Requirement:** REQ-184-03
- **Level:** L2 (`internal/cli/doc_drift_184_test.go`)
- **Step:** Read `docs/plans/roadmap.md` and assert it references tasks 178 through 184 as completed.

### TC-184-04: Full regression and diagram fitness check

- **Requirement:** REQ-184-04
- **Level:** L3
- **Step:** Run `make check` and confirm `All checks passed.`
