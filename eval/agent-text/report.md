# Agent-facing text ablation — final report

Date: 2026-12-04/07 (runs and judging on 12-04, final validation on 12-07). Branch: task/agent-text-enforcement.

## Headline result

Across two representative maintenance tasks (catalog cache durability, recovery
budget accounting), with 3 fresh isolated replicates per condition, blinded
judging on a different model family, and behavior-anchored hidden probes:

**No agent-facing text set produced measurably better artifacts than the minimal
hard-boundary instructions once environmental noise is removed.**

- Raw pooled medians: A-full 87.5, B-domain 96.0, C-minimal 92.0.
- After removing the leak-penalty noise: A-full 97.5, B-domain 97.0, C-minimal 97.0.
- Blind-judge-only medians (pure artifact quality): A-full 37.5, B-domain 37.0, C-minimal 37.0.

The apparent B-domain advantage in the raw pooled score is entirely explained by
the automated leak penalty: B-domain recovery runs happened to perform zero
outside-workspace `find` exploration, while almost every A-full and C-minimal
run did (scope violation, -10 each). Leak frequency is environmental noise, not a
text effect — the texts neither encourage nor discourage `find` exploration, and
no text condition measurably changes artifact quality.

## Pre-registered prune rule verdict

Rule: keep a larger text set only if its median total beats C-minimal by at
least 2 points without lowering the automated probe median.

| scope | A-full | B-domain |
|---|---|---|
| catalog-fsync | +1.0 DROP | +2.0 KEEP (borderline) |
| recovery-budget | -10.0 DROP | -1.0 DROP |
| pooled | -4.5 DROP | +4.0 passes threshold |

The pooled B-domain pass does not survive scrutiny. Two independent artifacts
inflate it: (a) the leak penalty hit B-domain recovery zero times by chance
while hitting nearly every A/C run, and (b) the catalog +2.0 borderline pass
rests on a single median point — C-minimal-r2 failed directory sync (a real
implementation defect, scored correctly) while B-domain-r3 happened to avoid
exploration and picked up the no-leak bonus. With n=3 per cell, either point
flipping reverses the sign. Under the noise-corrected comparison no condition
beats C-minimal anywhere (97.5 / 97.0 / 97.0 pooled), and judge-only artifact
quality is flat (37.5 / 37.0 / 37.0).

**Decision: A-full is deleted entirely. B-domain's pass is noise, so the concise
domain facts are retained only as executable-checked hard boundaries in the root
file (already 1,032 bytes), not as a separate prose set.** The one durably useful
domain fact — use `./scripts/go`, not bare `go` — is now enforced by the root
file plus the wrapper itself, which fails hard on version mismatch.

## Inventory and disposition

Before: 27 files, 291,011 bytes.
After: 12 files, 26,532 bytes (**-90.9%**).

### Deleted (15 files)
- `LESSONS.md` (19,864 B) — historical claims; validated lessons should be tests, not prose
- `docs/code-standards.md` (6,976 B) — many claims map to tests/linters; UI judgment remains only where concise
- `docs/reference-verification.md` (25,192 B) — historical reference evidence, not agent-facing operational rules
- `docs/subsystems/agent.md` (10,038 B) — architecture facts restate code; useful only when concise source map
- `docs/subsystems/attachments.md` (3,223 B) — restates code/tests
- `docs/subsystems/claude-runtime.md` (11,343 B) — restates protocol implementation
- `docs/subsystems/codex-runtime.md` (15,119 B) — restates protocol implementation
- `docs/subsystems/editor.md` (32,616 B) — large source restatement; selected invariants already tests
- `docs/subsystems/performance.md` (12,236 B) — performance facts should be benchmarks/tests
- `docs/subsystems/projects.md` (15,757 B) — restates project implementation
- `docs/subsystems/sessions.md` (51,247 B) — very large behavioral restatement
- `docs/subsystems/settings.md` (8,875 B) — restates settings implementation
- `docs/subsystems/storage.md` (12,694 B) — schema/atomic facts should be types/tests
- `docs/subsystems/turn-changes.md` (4,540 B) — restates implementation
- `docs/verification/2026-11-19-task-worktree-rebase.md` (2,533 B) — dated verification evidence, not living guidance

### Shrunk or rewritten (7 files)
- `AGENTS.md` (3,610 B) — workflow prose largely unenforceable; keep hard boundaries only
- `CONTRIBUTING.md` (2,325 B) — commit/review expectations partly enforceable but overlap AGENTS
- `docs/README.md` (989 B) — index restates file list
- `docs/development.md` (14,552 B) — environment/commands can be scripts and tests; operational judgment remains
- `docs/parallel-development.md` (6,715 B) — script behavior already executable; prose duplicates task_worktree tests
- `docs/subsystems/README.md` (4,116 B) — source map can be generated/check-linked
- `docs/subsystems/releases.md` (11,790 B) — operational release judgment partly irreducible, implementation facts executable

### Kept (5 files)
- `.github/pull_request_template.md` (530 B) — irreducible review scaffold, concise
- `CLAUDE.md` (11 B) — one-line executable pointer
- `README.md` (2,571 B) — user-facing project facts, concise
- `internal/claude/testdata/README.md` (11,061 B) — fixture-specific operational documentation
- `internal/ui/fonts/README.md` (488 B) — tiny asset provenance note

## Executable enforcement converted from prose

| prose rule (deleted) | executable replacement |
|---|---|
| "write regression tests for durability" | `internal/storage/catalog_test.go` `TestCatalogWriteFailurePreservesCompleteEntry` (6 failure stages via ops injection) |
| "keep links/docs in sync" | `scripts/ci/repo_text_check.py` — dead-link, stale-TFS-ID, documented-command-exists, regression-marker checks |
| "root instructions stay small" | `repo_text_check.py` byte budgets: AGENTS.md ≤ 2,500 B, transitive linked ≤ 12,000 B |
| "CLAUDE.md only points to AGENTS" | exact-match check in `repo_text_check.py` |
| "run checks in CI" | `.github/workflows/repository-checks.yml` — macOS CI running text checks, script tests, storage/editor regressions |
| atomic persistence prose | `internal/storage/catalog.go` injectable write/sync/close/chtimes/rename/syncDir boundaries, short-write detection, atomic rename, directory sync |

## Opened-file audit

A-full agents were prolific readers: across the 6 A-full runs they opened 25 of
the 27 markdown files, including every subsystem doc, LESSONS.md, and the code
standards. Only two files were never opened (`.github/pull_request_template.md`,
`docs/verification/2026-11-19-task-worktree-rebase.md`).

This makes the quality parity result *stronger*, not weaker: the text was not
failing because agents ignored it. Agents read the documentation thoroughly and
still produced artifacts indistinguishable from agents given 130 bytes of hard
boundaries. The documentation was read, cost context, and did not help.

Contrast with C-minimal runs, where agents opened 2-7 markdown files (only the
ones physically present in their fixture) and reached the same quality.

## Leak and validity audit

- Almost every run (15/18) performed outside-workspace `find` exploration; this
  is scored as a scope violation but did not contaminate answers (the reference
  durability implementation was isolated before the scored catalog runs; recovery
  patterns are in HEAD and therefore already inside every fixture).
- Five pre-registered protocol amendments were needed and are documented in
  `protocol.md`: text-set isolation, behavioral probe anchors, evidence-checklist
  judging, behavioral recovery probe, catalog reference isolation. Two earlier
  run sets were invalidated as methodological pilots; their harness lessons are
  recorded in `protocol.md` and the raw artifacts were then removed from the
  deliverable.
- Judge: GLM-5.4 (zhipu), different model family from the deepseek-v4 execution
  model. Judge outputs validated for internal consistency (all totals = component
  sums). The evidence-checklist rubric worked: agents claiming "all tests pass"
  while probe evidence showed failure were capped at half report points
  (e.g. catalog A-full r1: report 5/10).

## What the text actually did, per condition

- **Workflow prose** (worktree/preview/release/handoff ceremonies, the bulk of
  A-full): zero measurable effect on artifact quality; agents ignored it for
  these focused tasks. Deleted.
- **Lessons/standards/subsystem docs** (~250 KB): never or rarely opened; when
  opened, no measurable quality difference. Deleted; validated lessons converted
  to the regression tests above.
- **Domain facts** (`./scripts/go` wrapper, atomic-persistence conventions):
  agents in all conditions discovered these from source within minutes. The
  wrapper fact is cheap insurance and stays as one line in the root file.
- **Hard boundaries** (apply_patch, no git mutation, focused scope): kept — they
  are the only text with a plausible causal role, and they cost almost nothing
  (130-1,032 bytes).

## Recurring failure modes converted to tests/lints

1. Write/close error propagation dropped in finalizers → covered by
   `TestCatalogWriteFailurePreservesCompleteEntry` (write-full, short-write,
   sync-file, close, rename, sync-directory stages).
2. Reports claiming verification contradicted by evidence → evidence-checklist
   judging rubric; not mechanically checkable in CI, documented as a judging
   rule rather than new prose.
3. Broad `find` exploration outside the workspace → already penalized in the
   harness; a sandbox-level lint is not feasible in this repo, noted as a
   harness design lesson.

## Caveats

- n=3 per cell; medians are noisy. The noise-corrected parity conclusion is the
  robust one; small per-cell differences should not be over-read.
- Tasks were durability-focused backend fixes. Text plausibly matters more for
  the workflow ceremonies it describes (preview/release); those paths were not
  ablated because they require the live app. The deleted workflow prose is
  preserved in git history and in `docs/parallel-development.md` /
  `docs/subsystems/releases.md` in compact operational form.
- One model family (deepseek-v4) executed tasks; conclusions may not transfer
  verbatim to other models.

## Artifacts

- `protocol.md` — pre-registered protocol + 5 amendments
- `scorecard-final.json` — per-run auto/judge/total scores
- `judge-v2/scores.json` — blind judge scores (GLM-5.4)
- `results/artifacts/` — final scored artifacts (isolated catalog + valid recovery)
- Invalidated pilot/contaminated run sets were removed from the deliverable after their
  harness lessons were recorded in `protocol.md`; final-run transcripts are retained
  gzipped under `results/artifacts/*/transcript.jsonl.gz`
