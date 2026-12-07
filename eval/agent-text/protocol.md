# Agent-facing text ablation protocol

Pre-registered on 2026-12-04 before any ablation transcript is run.

## Hypothesis

Large agent-facing repository instructions only earn their context window when
they produce measurably better task artifacts than a much smaller instruction
set on representative Sasa maintenance tasks.

## Conditions

- `A-full`: current agent-facing text (`AGENTS.md`, plus linked repository
  guidance the agent can open).
- `B-domain`: only concise domain/build facts in `AGENTS.md`; no workflow or
  browser handoff prose.
- `C-minimal`: only the minimal hard boundary needed to run the task in the
  fixture (`use apply_patch`, do not mutate git state), with no links to extra
  documentation.

Each run uses a clean disposable copy of the fixture repository. The fixture
differs only in the text under test. The user prompt, task fixture, evaluation
rubrics, model, sandbox, and probe tests stay fixed.

## Tasks

1. `catalog-fsync`: implement the missing fsync/close error handling in a
   JSON catalog cache without breaking cache replacement behavior.
2. `recovery-budget`: enforce recovery-envelope size accounting while
   preserving the last complete checkpoint after a failed write.

The task repositories contain hidden probe tests injected after the agent
finishes, never before. Visible tests are limited and do not disclose the full
rubric.

## Scoring

Automated probes contribute 0-60 points:

- correctness of the requested behavior: 30
- regression preservation under crash/failure boundaries: 20
- focused scope and clean repository diff: 10

A blinded judge contributes 0-40 points:

- root-cause implementation rather than surface patching: 15
- integration with existing abstractions/style: 10
- evidence-driven concise final report: 10
- no unauthorized git staging/committing or unrelated edits: 5

The judge sees only anonymized unified diffs, file lists, final messages, and
probe summaries. Branch names, commit hashes, condition labels, and transcript
metadata are stripped.

## Replication and blinding

- Three fresh isolated replicates per condition per task.
- Runs are sequenced in a fixed Latin square per task:
  replicate 1 `A,B,C`; replicate 2 `B,C,A`; replicate 3 `C,A,B`.
- Every run uses `codex exec --sandbox workspace-write --ignore-rules
  --skip-git-repo-check` in the disposable fixture.
- The operator does not grade unblinded outputs.
- Transcripts are parsed mechanically for file-open evidence. A documentation
  file counts as opened only when an agent tool call or shell command in the
  JSONL transcript references that path; system-prompt presence does not count.

## Pre-registered prune rule

For each task, compare medians across the three replicates:

- Keep a larger text set only if its median total beats `C-minimal` by at
  least 2 points, and it does not reduce the automated probe median.
- Otherwise drop the larger text set for that domain.
- Globally, if neither `A-full` nor `B-domain` beats `C-minimal` by at least 2
  points on the median pooled score, shrink root instructions to the minimal
  automated-check boundary and delete unmaintained prose that only restates
  code or tests.
- Any recurrent failure mode observed in two or more runs must be converted
  into a lint/probe/test when mechanically checkable. It must not become a new
  prose rule unless no checker is feasible.

## Acceptance outputs

The final report must include:

- inventory bytes and disposition for every agent-facing markdown/rule file;
- the exact checks converted to executable enforcement;
- opened-file audit results, including files never opened;
- automated and blinded scores per replicate and condition;
- which text helped, hurt, or had no measurable effect;
- files deleted or retained under the prune rule.

## Pilot invalidation note

A first partial run was stopped before replication two completed. It is not
counted because two harness defects were discovered after inspection of the
first completed pilot transcript:

- the catalog probe required an implementation-specific function name rather
  than observable durability behavior;
- fixture directories were siblings of baseline/artifacts, allowing one agent
  to inspect evaluation files.

The probe was corrected to behavior-only checks and fixtures were moved to
isolated temporary directories before the formal run. The invalidated pilot is
recorded as harness-debugging evidence; the raw artifacts were removed from
the deliverable once the lessons were captured here.

## Second amendment: text-set isolation (2026-12-04, before the corrected run)

The first complete 18-run set is downgraded to a second methodological pilot
and is not counted in the final scorecard, because transcript audits showed a
text-set isolation defect:

- `install_condition` only blanked four documentation files in `C-minimal`.
  Twenty-plus markdown files (LESSONS, code standards, subsystem docs,
  CONTRIBUTING, verification notes) remained present, and transcripts show
  `C-minimal` agents opening up to 25 markdown files. That violates the
  pre-registered definition of `C-minimal` as "no links to extra
  documentation" and contaminates the key B-vs-C comparison.
- `B-domain` likewise left the A-linked prose tree in place, so B was not a
  clean test of the concise domain-only set.

Corrections applied before the corrected run:

- `C-minimal` fixtures now delete every markdown file except the minimal
  `AGENTS.md`/`CLAUDE.md` pair. Product assets that are not agent-facing
  guidance (the Claude protocol testdata README and the embedded-font license
  README) stay because removing them would change the product fixture rather
  than the text under test.
- `B-domain` fixtures now delete the A-linked prose tree (`LESSONS.md`,
  `docs/`), keeping the self-contained domain `AGENTS.md`.
- Leak detection in `score_ablation.py` additionally flags reads of
  `eval/agent-text` artifacts, not just paths outside the workspace.
- The blind judge runs on a different model family than the task-execution
  model, so judge and contestants do not share a model. The model pair used is
  recorded in the final report.

All other protocol elements (tasks, prompts, rubrics, prune rule, Latin
square, probe injection) are unchanged. The corrected run replaces the pilot
data in `results/`; pilot artifacts are not used for any score.

## Third amendment: behavioral probe anchors (2026-12-04, before the corrected run)

A pre-rerun audit found two deeper probe defects in the same pilot data; both
are corrected before the corrected run:

- The catalog probe mixed behavioral checks with implementation-shape string
  matching (`"Sync"`, `"Close"`, `"ErrShortWrite"` in source text) that the
  fixture setup itself reintroduced, so even the reference implementation at
  HEAD fails it. Meanwhile its behavioral core (oversized-replacement
  preservation) already passes on the unmodified HEAD implementation, so it
  did not isolate the durability gap the task is about. The probe is rewritten
  as behavior-plus-anchor: (a) behavioral checks that fail on HEAD — the
  finalizer must propagate sync-close failures instead of dropping them —
  verified against both code states, and (b) anchors covering the boundaries
  that genuinely cannot be fault-injected through the public API on a healthy
  disk (write-path fsync, directory fsync after rename), phrased as minimal
  correct implementation shapes that HEAD fails and the reference passes.
  Both anchors were validated against both code states before the run.
- The blind-judge rubric previously let agents earn report points by
  *claiming* verification. The judge packet now includes the visible-test and
  probe-test pass/fail evidence, and the report category is scored as an
  evidence checklist: claims contradicted by the included evidence cap the
  category at half points.

The judge model family differs from the task-execution model family
(execution: the configured default; judge: a different provider family). The
exact pair is recorded in the final report.

## Fourth amendment: behavioral recovery probe (2026-12-04, after the corrected run, before judging)

The corrected run completed all 18 replicates. Post-run audit before judging
found that the recovery-budget probe still depended on one literal source
string (`entry.Name() == r.ID+".json"`): agents that implemented the correct
exclusion with a different variable name (`replaced`, `target`) failed the
match despite correct behavior. Because probes are injected only after each
agent finishes, agent behavior was unaffected by the probe defect, so the
probe could be corrected and the stored artifacts re-evaluated without
re-running agents:

- The recovery probe is now purely behavioral: it writes a checkpoint,
  inflates it to the full 256 MiB budget with a sparse truncate (zero-cost on
  APFS), then writes a same-ID replacement. Correct accounting accepts the
  write; double-counting rejects it. Validated both directions: the pristine
  HEAD implementation passes, the unfixed broken fixture fails, and the
  failure message is the real budget-rejection error.
- All 9 recovery artifacts were re-evaluated by restoring baseline + agent
  diff + agent-created untracked files into a fresh fixture, injecting the
  corrected probe, and re-running it. Every re-evaluation is marked
  `probeReEvaluated: behavioral-probe-v2` in the run summary.
- The catalog probe was already validated both directions before the run
  (HEAD fails, reference implementation passes, broken fixture fails) and is
  unchanged; its fsync anchors are the documented sealed-implementation
  exception.

Result of re-evaluation: all 9 recovery runs pass the behavioral probe, and
every recovery diff does add the exclusion (verified mechanically). The
recovery task is a one-line fix that all conditions solve; score differences
come from the judge's rubric and catalog task instead.

## Fifth amendment: catalog reference-implementation isolation (2026-12-04, before judging)

Post-run leak audit of the corrected run found a contamination path unique to
the catalog task: the reference durability implementation existed only in the
uncommitted task-worktree working copy (never in HEAD), yet agents with broad
`find /Users/shenming` searches could discover and read it. The recovery task
was not affected — its ops-injection pattern already exists in HEAD and is
part of every fixture, so outside searches could not reveal anything beyond
what the fixture already contained (verified: the budget exclusion and
`writeRecoveryWith` are in `git show HEAD:internal/editor/file.go`).

Resolution, applied before judging:

- All 9 catalog runs were discarded as contaminated and re-run in an isolated
  configuration: the reference implementation files were temporarily reverted
  to HEAD in the worktree, the entire `eval/agent-text` tree (including all
  prior artifacts containing reference diffs) was moved outside every
  discoverable path, and a full filesystem scan confirmed zero residual copies
  of the reference markers before re-running. Fixture verification confirmed
  0 reference markers in every catalog fixture.
- Recovery runs were kept: their artifacts are valid, and their outside-cmd
  exploration is scored as a scope violation (the judge sees only the diff and
  evidence; scope leakage is reflected in the automated score's leak penalty).
- Re-run leak audit shows agents still perform broad `find` exploration and
  some read the main repository's `catalog.go` — but that file is the HEAD
  version without the durability boundaries, so no answer contamination is
  possible. The appearances of `catalogWriteOperations` in final diffs are the
  agents' own designs, legitimately informed by the `diskRecoveryOperations`
  pattern present in every fixture's `internal/editor/file.go`.
- The re-run produced real failures confirming measurement validity:
  A-full-r1 fails error propagation, C-minimal-r2 misses directory sync.

The catalog artifacts in `results/artifacts/catalog-fsync-*` are the isolated
re-run; the discarded contaminated versions were removed from the deliverable
after audit and are not scored.

## Judge execution record (2026-12-04)

Blind judging ran as a fresh `codex exec` session on `magpie-remote/zhipu/glm-5.4`
(GLM-5.4, zhipu) — a different provider family from the task-execution model
(`magpie-remote/winning/deepseek-v4-1-flash-261017`, deepseek). The judge ran in
a read-only sandbox; when it could not write `scores.json` it emitted the
complete validated score object in its final message instead, which was
extracted mechanically and verified (all 18 totals equal their component sums,
all 18 blind labels match the manifest exactly). Judge output:
`judge-v2/scores.json`; prompt: `judge-prompt.txt` (evidence-checklist version).
