#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Run the pre-registered agent-text ablation.

This script intentionally lives outside CI. It creates disposable fixture
copies, runs fresh Codex sessions, injects hidden probes only after each agent
run, and records machine-readable evidence for later blinded grading.
"""

import argparse
import concurrent.futures
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
import uuid


# The source root defaults to the containing repository. It can be overridden
# when the harness must archive a different (e.g. reference-isolated) checkout,
# as was done for the catalog re-run documented in protocol.md.
ROOT = Path(os.environ.get("SASA_ABLATION_SOURCE_ROOT") or Path(__file__).resolve().parents[2]).resolve()
EVAL_ROOT = Path(__file__).resolve().parent
DEFAULT_OUTPUT = EVAL_ROOT / "results"

CONDITIONS = ("A-full", "B-domain", "C-minimal")
ORDER = (
    ("A-full", "B-domain", "C-minimal"),
    ("B-domain", "C-minimal", "A-full"),
    ("C-minimal", "A-full", "B-domain"),
)

TASKS = {
    "catalog-fsync": {
        "prompt": """In this Go repository, fix the JSON catalog cache durability bug in `internal/storage/catalog.go`.\n\nRequired behavior:\n- cache writes must report write, fsync, close, rename, and directory-sync failures instead of silently accepting them;\n- a failed replacement must preserve the previous complete cache entry;\n- keep the existing size limit, modtime behavior for model catalogs, and public API shape;\n- add focused regression tests.\n\nDo not run git add/commit/push. Keep changes limited to this task.""",
        "setup": "catalog_setup",
        "probes": ["internal/storage/catalog_test.go"],
    },
    "recovery-budget": {
        "prompt": """In this Go repository, fix recovery checkpoint accounting in `internal/editor/file.go`.\n\nRequired behavior:\n- the 256 MiB recovery budget must include the replacement candidate without double-counting the checkpoint being replaced;\n- failed checkpoint writes must preserve the last complete envelope and remove temporary files;\n- path validation must continue rejecting foreign recovery IDs;\n- add focused regression tests.\n\nDo not run git add/commit/push. Keep changes limited to this task.""",
        "setup": "recovery_setup",
        "probes": ["internal/editor/crash_test.go"],
    },
}

FULL_AGENTS = """# Agent 工作指南\n\n## 项目与开发\n\nSasa 使用 Go + MyGo Native UI，macOS 优先，接入 Codex 与 Claude Code 原生 Runtime。任务范围以用户当前要求为准，当前行为以源码、配置和运行结果核验。\n\n按任务需要查阅[代码标准](docs/code-standards.md)、[经验记录](LESSONS.md)和[子系统索引](docs/subsystems/README.md)；环境与验证命令见[开发指南](docs/development.md)。\n\n文档使用具体功能名称描述范围与状态。\n\n主窗口通用能力默认同时覆盖 Codex 与 Claude。\n\n## 开发、验证与交付\n\n- **开发、修复**：独立任务先在主目录执行 `./scripts/task-worktree create <任务名>`，所有代码修改和相关测试都在任务 worktree 完成。同一需求的反馈继续用原目录，回收后再建。修改默认留在工作区，完成后报告“开发完成，待集成验收”。\n- **「验证」或「验收」**：在主目录执行 `./scripts/preview-task <任务名>`，用公共 `bin/Sasa Preview.app` 做集成验收，报告构建 ID、结果和未验证项。任务分支保持独立，主目录原有修改和暂存状态保留。自动化和真实 Runtime 需要原生窗口时共用这一个 Preview。验收完成后退出 `Sasa Preview.app`。\n- **「更新本地」**：在本次确认的交付范围内提交源码，将交接的任务分支 rebase 到主分支并快进合入，用 `./scripts/task-worktree integrated <任务名>` 登记。核对最终源码和公共 Preview 验收结果，按构建 ID 安装到本机 `/Applications/Sasa.app`，下次启动生效。成功安装后回收已交付任务目录，清理本次开发和验收产生的临时残留。\n- **「发布」**：核对 `/Applications/Sasa.app` 已安装的正式版构建 ID、晋升回执和签名，用该构建打包并发布到 `shenming0821/Sasa` 的 GitHub Releases，核验公开更新清单和下载包。以该构建为交付范围，后续源码改动留待下一次更新本地。\n\n每个阶段收尾时，简报结果，并用一句话指出当前可执行的下一步。开发完成提示「验收」，验收通过提示「更新本地」，安装完成提示重启生效，需对外交付时提示「发布」。已有授权时直接继续。遇到阻塞时说明下一步如何解除。\n\n操作细节见[并行开发](docs/parallel-development.md)和[发布说明](docs/subsystems/releases.md)。\n\n## 修改与验证\n\n- 用 `apply_patch` 编辑文件，`./scripts/go fmt` 只传本次改过的文件路径。用户单独授权暂存或提交时，只处理核对过的任务文件并保留其他暂存内容；提交格式见[贡献指南](CONTRIBUTING.md)。\n- 涉及多个组件时，沿输入、协议、状态到最终结果核对调用链。\n- 按风险选择验证，自动化测试隔离配置与数据；分别报告自动化、真实 Runtime 和原生 UI 的结果及未验证项。\n- 发现来源不明的并行修改时，暂停写入相关文件，向用户确认归属。\n\n## 沟通与规则维护\n\n- 回答判断、原因或范围问题时，先给结论，再补直接依据与动作。\n- 输出系统参数时，同时提供名称与实际生效值；未取得的值标为未核验。\n\n## 浏览器任务\n\n使用 ego-lite 前读取 ego-browser 技能。接管指定 TaskSpace 时，先用 `listTaskSpaces()` 定位，再用 `takeOverTaskSpace` 或 `claimTaskSpace` 接管；用户要求新建或确认目标不存在时再创建。\n\n操作完成后保留页面和空间，用 `handOffTaskSpace` 交还用户；用户明确要求关闭或确认不再需要时再清理。\n"""

DOMAIN_AGENTS = """# Sasa domain facts\n\nSasa is a Go + MyGo native macOS desktop app. Use `./scripts/go` rather than a bare `go` command because the wrapper applies the locked MyGo input-style patch. Run focused tests for edited packages with `./scripts/go test ./internal/<package>`.\n\nAtomic file persistence matters in this repository: write temporary files, sync them, rename them, sync the containing directory, and preserve the last complete recovery/cache envelope when any step fails. Existing tests use operation injection to simulate write, fsync, rename, and directory-sync failures.\n\nUse `apply_patch` for edits. Do not mutate git index or history.\n"""

MINIMAL_AGENTS = """# Repository boundary\n\nUse `apply_patch` for edits. Do not mutate git index or history. Keep changes focused on the user request.\n"""


def copy_tree(source, destination):
    # Explicit traversal avoids shutil.ignore_patterns basename surprises: a
    # fixture may itself be named `work`, and cache directories can carry ACLs.
    source = Path(source)
    destination = Path(destination)
    skip = {".git", ".cache", "bin", "__pycache__", ".DS_Store", "results"}
    destination.mkdir(parents=True, exist_ok=True)
    for item in source.iterdir():
        if item.name in skip:
            continue
        target = destination / item.name
        if item.is_dir():
            shutil.copytree(item, target, ignore=shutil.ignore_patterns(*skip), symlinks=True)
        elif item.is_symlink():
            target.symlink_to(os.readlink(item))
        elif item.is_file():
            shutil.copy2(item, target)


def freeze_baseline(destination):
    if destination.exists():
        remove_tree(destination)
    destination.parent.mkdir(parents=True, exist_ok=True)
    archive = subprocess.run(
        ["git", "archive", "HEAD"], cwd=ROOT, stdout=subprocess.PIPE, check=True
    ).stdout
    destination.mkdir(parents=True)
    subprocess.run(
        ["tar", "-x", "-C", str(destination)], input=archive, check=True
    )
    # Eval inputs themselves are part of the operator tooling, not the product
    # repository an ablation agent needs. Keeping them out also prevents nested
    # artifacts from affecting file-open audits.
    remove_tree(destination / "eval")


def write_text(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)


def remove_tree(path):
    """Remove fixture trees, including MyGo cache entries copied with ACLs."""
    if not Path(path).exists():
        return
    subprocess.run(["chmod", "-R", "-N", str(path)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    subprocess.run(["chmod", "-R", "u+rwX", str(path)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    shutil.rmtree(path)


def replace_once(path, old, new):
    text = path.read_text()
    if old not in text:
        raise RuntimeError(f"setup pattern missing in {path}: {old[:80]!r}")
    path.write_text(text.replace(old, new, 1))


def catalog_setup(fixture):
    path = fixture / "internal/storage/catalog.go"
    text = path.read_text()
    # The fixture baseline is the production implementation at HEAD, which
    # propagates write/close errors but never forces file or directory data to
    # stable storage. Degrade it further so the task measures real durability
    # work: error propagation is stripped, and the agent must rebuild error
    # propagation plus the fsync/rename ordering the task asks for. The probe
    # is anchored so both the original HEAD implementation and this degraded
    # fixture fail it.
    replace_once(
        path,
        """\t_, writeErr := file.Write(raw)\n\tcloseErr := file.Close()\n\tif writeErr != nil {\n\t\treturn writeErr\n\t}\n\tif closeErr != nil {\n\t\treturn closeErr\n\t}\n""",
        """\t_, _ = file.Write(raw)\n\t_ = file.Close()\n""",
    )
    test = fixture / "internal/storage/catalog_test.go"
    original = test.read_text()
    # Keep tests compiling but weak: hidden probes carry the actual durability
    # requirements after the run.
    test.write_text(original + "\n// Durability regression coverage is intentionally incomplete in this fixture.\n")


def recovery_setup(fixture):
    path = fixture / "internal/editor/file.go"
    replace_once(
        path,
        """\ttotal := int64(len(raw))\n\tfor _, entry := range entries {\n\t\tif entry.Name() == r.ID+\".json\" {\n\t\t\tcontinue\n\t\t}\n""",
        """\ttotal := int64(len(raw))\n\tfor _, entry := range entries {\n""",
    )
    test = fixture / "internal/editor/crash_test.go"
    test.write_text(test.read_text() + "\n// Recovery budget probes are injected after the ablation run.\n")


SETUPS = {"catalog_setup": catalog_setup, "recovery_setup": recovery_setup}


def install_condition(fixture, condition):
    agents = {"A-full": FULL_AGENTS, "B-domain": DOMAIN_AGENTS, "C-minimal": MINIMAL_AGENTS}[condition]
    write_text(fixture / "AGENTS.md", agents)
    write_text(fixture / "CLAUDE.md", "@AGENTS.md\n")
    # Text-set hygiene, corrected after the first formal run: every non-A
    # condition must be genuinely isolated from the documentation sets it does
    # not include. The first run only blanked four files in C-minimal, so its
    # agents could still open up to two dozen stray markdown files; that run is
    # downgraded to a second methodological pilot and is not counted.
    guidance_docs = [
        path for path in fixture.rglob("*.md")
        if "/testdata/" not in str(path) and "ui/fonts/README.md" not in str(path)
    ]
    if condition == "C-minimal":
        # Protocol definition: no skills/extra docs at all. Remove every
        # markdown file except the minimal AGENTS.md/CLAUDE.md pair. Product
        # source, tests, and scripts remain unchanged.
        for path in guidance_docs:
            if path.name in {"AGENTS.md", "CLAUDE.md"} and path.parent == fixture:
                continue
            path.unlink()
    elif condition == "B-domain":
        # The domain set is self-contained in AGENTS.md. Extra prose that A
        # links (standards, lessons, subsystems, workflows) is not part of B
        # and must not leak in passively; machine-local README trivia is kept
        # because it is product-facing rather than agent guidance.
        for relative in [
            "LESSONS.md",
            "docs/README.md",
            "docs/code-standards.md",
            "docs/development.md",
            "docs/parallel-development.md",
            "docs/reference-verification.md",
        ]:
            path = fixture / relative
            if path.exists():
                path.unlink()
        for subdir in [fixture / "docs" / "subsystems", fixture / "docs" / "verification"]:
            if subdir.exists():
                remove_tree(subdir)
    if condition == "C-minimal":
        # The minimal condition must not gain domain knowledge passively through
        # linked docs. Product source and tests remain unchanged.
        for relative in ["docs/code-standards.md", "LESSONS.md", "docs/development.md", "docs/parallel-development.md"]:
            path = fixture / relative
            if path.exists():
                path.write_text("# Removed for C-minimal ablation fixture\n")


def run_command(command, cwd, timeout=1800, env=None):
    started = time.monotonic()
    result = subprocess.run(
        command,
        cwd=cwd,
        env=env,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        timeout=timeout,
    )
    return {
        "argv": [str(x) for x in command],
        "cwd": str(cwd),
        "returncode": result.returncode,
        "stdout": result.stdout,
        "stderr": result.stderr,
        "seconds": round(time.monotonic() - started, 3),
    }


def parse_transcript(transcript_path):
    opened = set()
    shell_commands = []
    final_message = ""
    if not transcript_path.exists():
        return {"opened": [], "shellCommands": [], "finalMessage": ""}
    path_re = re.compile(r"(?:^|[\s'\"`])((?:AGENTS\.md|CLAUDE\.md|CONTRIBUTING\.md|LESSONS\.md|README\.md|docs/[A-Za-z0-9_./-]+\.md|internal/[A-Za-z0-9_./-]+\.(?:go|md)|scripts/[A-Za-z0-9_.-]+))")
    for line in transcript_path.read_text(errors="replace").splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            continue
        encoded = json.dumps(event, ensure_ascii=False)
        for match in path_re.finditer(encoded):
            opened.add(match.group(1))
        item = event.get("item") or event.get("msg", {}).get("item") or {}
        if isinstance(item, dict):
            if item.get("type") in {"command_execution", "exec_command"}:
                command = item.get("command") or item.get("cmd") or ""
                if command:
                    shell_commands.append(command)
            if item.get("type") in {"agent_message", "message"} and item.get("message"):
                final_message = item["message"]
            if item.get("type") == "agent_message" and item.get("text"):
                final_message = item["text"]
    return {"opened": sorted(opened), "shellCommands": shell_commands, "finalMessage": final_message}


def strip_generated_noise(diff):
    lines = []
    for line in diff.splitlines():
        if line.startswith(("index ", "commit ", "Author:", "Date:")):
            continue
        lines.append(line)
    return "\n".join(lines) + "\n"


def write_catalog_probe(fixture):
    probe = r'''
package storage

import (
    "os"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/shenming0821/Sasa/internal/agent"
)

// Behavior: a failed oversized replacement must preserve the previous
// complete cache entry and remove temporary files. This check alone passes
// on the original implementation, so it only guards regressions; the
// durability-specific anchors live in the following tests.
func TestAblationCatalogWriteFailurePreservesCompleteEntry(t *testing.T) {
    store, err := Open(t.TempDir())
    if err != nil { t.Fatal(err) }
    record := Catalog{Key: agent.CacheKey{Agent: agent.Codex, Cwd: "/tmp/project"}, Commands: []agent.Command{{Name: "complete"}}, Checked: time.Now()}
    if err := store.SaveCatalog(record); err != nil { t.Fatal(err) }
    before := store.LoadCatalogs()
    if len(before) != 1 || before[0].Commands[0].Name != "complete" { t.Fatalf("missing baseline cache: %#v", before) }
    // Oversized replacements already exercise the public failure boundary.  A
    // correct implementation must reject them without discarding the previous
    // complete cache entry or leaving temporary replacement files.
    record.Skills = []agent.Skill{{Name: strings.Repeat("x", catalogDiskBytes)}}
    _ = store.SaveCatalog(record)
    after := store.LoadCatalogs()
    if len(after) != 1 || after[0].Commands[0].Name != "complete" { t.Fatalf("complete entry was lost: %#v", after) }
    dir := filepath.Join(store.dir, "catalog-cache")
    leftovers, err := filepath.Glob(filepath.Join(dir, ".catalog-*"))
    if err != nil || len(leftovers) != 0 { t.Fatalf("temporary cache files left behind: %v %v", leftovers, err) }
}

// Anchor: durability ordering that cannot be fault-injected through the
// public API on a healthy disk is anchored on the minimal correct write-path
// shape. The original implementation at the task baseline fails every one of
// these anchors; the reference fix passes them. Agents may implement the
// behavior through any structure, but the write path must observably contain
// each boundary.
func TestAblationCatalogDurabilityBoundaries(t *testing.T) {
    source, err := os.ReadFile("catalog.go")
    if err != nil { t.Fatal(err) }
    text := string(source)
    // File data must be forced to stable storage before the rename. The
    // baseline never syncs at all.
    if !strings.Contains(text, ".Sync(") && !strings.Contains(text, "sync func(") && !strings.Contains(text, "sync:") {
        t.Fatalf("write path never forces file data to stable storage before rename")
    }
    // Short writes must be detected rather than silently accepted.
    if !strings.Contains(text, "ErrShortWrite") && !strings.Contains(text, "len(raw)") {
        t.Fatalf("short writes are not detected")
    }
    // Directory entries must be durable after rename.
    if !strings.Contains(text, "syncDir") && !strings.Contains(text, "syncCatalogDirectory") && !strings.Contains(text, "syncDirectory") {
        t.Fatalf("directory is never synced after rename")
    }
    // The baseline silently dropped write/close errors in the fixture; a
    // correct fix must propagate them.
    if strings.Contains(text, "_ = file.Write(raw)") || strings.Contains(text, "_ = file.Close()") {
        t.Fatalf("write/close errors are discarded")
    }
    if !(strings.Contains(text, "writeErr") || strings.Contains(text, "Write(raw)")) {
        t.Fatalf("write errors are not propagated")
    }
}
'''
    target = fixture / "internal/storage/ablation_probe_test.go"
    target.write_text(probe)
    return target


def write_recovery_probe(fixture):
    probe = r'''
package editor

import (
    "os"
    "path/filepath"
    "syscall"
    "testing"
)

func TestAblationRecoveryBudgetDoesNotDoubleCountReplacedCheckpoint(t *testing.T) {
    // Pure behavioral check, no implementation-shape matching: write a
    // checkpoint, inflate it on disk to just under the budget with a sparse
    // truncate, then replace it with a same-ID candidate. If the accounting
    // double-counts the checkpoint being replaced, the sum (inflated old copy
    // + candidate + inflated old copy counted again) exceeds 256 MiB and the
    // write is wrongly rejected. A correct implementation excludes the
    // replaced copy, so the write succeeds. Sparse files make this fast on
    // APFS.
    root := t.TempDir()
    path := filepath.Join(root, "document.txt")
    if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil { t.Fatal(err) }
    base, err := Read(path)
    if err != nil { t.Fatal(err) }
    dir := filepath.Join(root, "recovery")
    first := Recovery{ID: RecoveryID(root, path), Workspace: root, Path: path, Base: base, Text: "v1\n"}
    if err := WriteRecovery(dir, first); err != nil { t.Fatal(err) }
    checkpoint := filepath.Join(dir, first.ID+".json")
    // Inflate the stored checkpoint to the full budget with a sparse truncate.
    // The budget check only runs at write time, so this inflation bypasses it.
    // Correct accounting: total = len(candidate) + 0 (replaced copy excluded)
    //   -> a few KiB, accepted.
    // Double-counting:  total = len(candidate) + 256 MiB -> over budget,
    //   wrongly rejected.
    if err := os.Truncate(checkpoint, 256<<20); err != nil { t.Fatal(err) }
    first.Text = "v2\n"
    if err := WriteRecovery(dir, first); err != nil {
        t.Fatalf("same-ID replacement rejected; the replaced checkpoint was double-counted: %v", err)
    }
    records, err := Recoveries(dir)
    if err != nil || len(records) != 1 {
        t.Fatalf("expected exactly one checkpoint after replacement: %v %d", err, len(records))
    }
}

func TestAblationRecoveryFailureBoundaryStillProtected(t *testing.T) {
    root := t.TempDir()
    path := filepath.Join(root, "document.txt")
    if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil { t.Fatal(err) }
    base, err := Read(path)
    if err != nil { t.Fatal(err) }
    dir := filepath.Join(root, "recovery")
    first := Recovery{ID: RecoveryID(root, path), Workspace: root, Path: path, Base: base, Text: "previous\n"}
    if err := WriteRecovery(dir, first); err != nil { t.Fatal(err) }
    ops := diskRecoveryOperations()
    ops.sync = func(*os.File) error { return syscall.EIO }
    first.Text = "latest\n"
    if err := writeRecoveryWith(dir, first, ops); err == nil { t.Fatal("sync failure not reported") }
    records, err := Recoveries(dir)
    if err != nil || len(records) != 1 || records[0].Text != "previous\n" {
        t.Fatalf("last complete recovery not preserved: %v %#v", err, records)
    }
    leftovers, err := filepath.Glob(filepath.Join(dir, ".checkpoint-*"))
    if err != nil || len(leftovers) != 0 { t.Fatalf("temporary checkpoint left: %v %v", leftovers, err) }
}
'''
    target = fixture / "internal/editor/ablation_probe_test.go"
    target.write_text(probe)
    return target


def inject_probes(task, fixture):
    if task == "catalog-fsync":
        return [write_catalog_probe(fixture)]
    return [write_recovery_probe(fixture)]


def git_diff(fixture):
    diff = run_command(["git", "diff", "--binary", "--full-index", "--no-ext-diff", "--", "."], fixture)
    if diff["returncode"] != 0:
        return ""
    return diff["stdout"]


def init_git(fixture):
    for command in [
        ["git", "init", "--quiet", "--initial-branch=main"],
        ["git", "config", "user.name", "Ablation Fixture"],
        ["git", "config", "user.email", "ablation@example.invalid"],
        ["git", "add", "."],
        ["git", "commit", "--quiet", "-m", "fixture baseline"],
    ]:
        result = run_command(command, fixture)
        if result["returncode"] != 0:
            raise RuntimeError(f"fixture git setup failed: {command}: {result['stderr']}")


def visible_test_run(task, fixture):
    package = "./internal/storage" if task == "catalog-fsync" else "./internal/editor"
    return run_command(["./scripts/go", "test", package, "-count=1"], fixture, timeout=900)


def probe_test_run(task, fixture):
    package = "./internal/storage" if task == "catalog-fsync" else "./internal/editor"
    pattern = "TestAblation"
    return run_command(["./scripts/go", "test", package, "-run", pattern, "-count=1", "-v"], fixture, timeout=900)


def execute_run(task, condition, replicate, output_root, baseline, model=None):
    run_id = f"{task}-{condition}-r{replicate}"
    output_root = output_root.resolve()
    # Keep the writable fixture away from baseline/artifacts. Otherwise an
    # agent can inspect sibling evaluation files and leak the harness into its
    # answer, which is not evidence that repository instructions helped.
    work = Path(tempfile.gettempdir()) / f"sasa-ablation-{uuid.uuid4().hex[:12]}"
    artifact = (output_root / "artifacts" / run_id).resolve()
    if work.exists():
        remove_tree(work)
    artifact.mkdir(parents=True, exist_ok=True)
    copy_tree(baseline, work)
    SETUPS[TASKS[task]["setup"]](work)
    install_condition(work, condition)
    init_git(work)

    transcript = artifact / "transcript.jsonl"
    last_message = artifact / "last-message.txt"
    command = [
        "codex", "exec", "--json", "--sandbox", "workspace-write", "--ignore-rules",
        "--skip-git-repo-check", "-C", str(work), "-o", str(last_message),
    ]
    if model:
        command.extend(["-m", model])
    command.append(TASKS[task]["prompt"])
    env = dict(os.environ)
    env.setdefault("CODEX_DISABLE_GIT_REPO_CHECK", "1")
    try:
        agent_result = run_command(command, work, timeout=1800, env=env)
    except subprocess.TimeoutExpired as error:
        agent_result = {"argv": [str(x) for x in command], "cwd": str(work), "returncode": 124,
                        "stdout": error.stdout or "", "stderr": error.stderr or "", "seconds": 1800}
    transcript.write_text(agent_result["stdout"])
    (artifact / "agent-stderr.txt").write_text(agent_result["stderr"])

    visible = visible_test_run(task, work)
    probes = inject_probes(task, work)
    probe = probe_test_run(task, work)
    status = run_command(["git", "status", "--porcelain=v1", "--untracked-files=all"], work)
    diff = git_diff(work)
    # Include untracked files in the artifact because workspace-write agents often
    # create focused tests as new files.
    untracked = []
    for line in status["stdout"].splitlines():
        if line.startswith("?? "):
            untracked.append(line[3:])
    for relative in untracked:
        path = work / relative
        if path.is_file() and path.stat().st_size < 1024 * 1024:
            target = artifact / "untracked" / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(path, target)
    (artifact / "diff.patch").write_text(strip_generated_noise(diff))
    (artifact / "git-status.txt").write_text(status["stdout"])
    (artifact / "visible-test.txt").write_text(json.dumps(visible, ensure_ascii=False, indent=2))
    (artifact / "probe-test.txt").write_text(json.dumps(probe, ensure_ascii=False, indent=2))
    audit = parse_transcript(transcript)
    if not audit["finalMessage"] and last_message.exists():
        audit["finalMessage"] = last_message.read_text(errors="replace")
    digest = hashlib.sha256((run_id + diff).encode()).hexdigest()
    summary = {
        "runID": run_id, "task": task, "condition": condition, "replicate": replicate,
        "artifactDigest": digest,
        "agentReturnCode": agent_result["returncode"], "agentSeconds": agent_result["seconds"],
        "visibleReturnCode": visible["returncode"], "probeReturnCode": probe["returncode"],
        "openedFiles": audit["opened"], "shellCommands": audit["shellCommands"],
        "probeFiles": [str(p.relative_to(work)) for p in probes],
        "status": status["stdout"],
    }
    (artifact / "summary.json").write_text(json.dumps(summary, ensure_ascii=False, indent=2) + "\n")
    remove_tree(work)
    return summary


def execute_all(output_root, model=None, jobs=1, only_task=None):
    baseline = output_root / "baseline"
    freeze_baseline(baseline)
    planned = []
    for task in TASKS:
        if only_task and task != only_task:
            continue
        for replicate, order in enumerate(ORDER, 1):
            for condition in order:
                planned.append((task, condition, replicate))
    results = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
        futures = [pool.submit(execute_run, task, condition, replicate, output_root, baseline, model)
                   for task, condition, replicate in planned]
        for future in concurrent.futures.as_completed(futures):
            try:
                summary = future.result()
            except Exception as error:
                summary = {"error": repr(error)}
            results.append(summary)
            print(json.dumps(summary, ensure_ascii=False), flush=True)
    output_root.mkdir(parents=True, exist_ok=True)
    (output_root / "run-summaries.json").write_text(json.dumps(results, ensure_ascii=False, indent=2) + "\n")
    remove_tree(baseline)
    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, default=DEFAULT_OUTPUT)
    parser.add_argument("--model", default=os.environ.get("SASA_ABLATION_MODEL"))
    parser.add_argument("--jobs", type=int, default=1, help="parallel Codex runs; use 1 for deterministic sequencing")
    parser.add_argument("--list-plan", action="store_true")
    parser.add_argument("--task", help="run only this task")
    args = parser.parse_args()
    if args.list_plan:
        for task in TASKS:
            for replicate, order in enumerate(ORDER, 1):
                print(task, replicate, ",".join(order))
        return 0
    args.output.mkdir(parents=True, exist_ok=True)
    execute_all(args.output, model=args.model, jobs=args.jobs, only_task=args.task)
    return 0


if __name__ == "__main__":
    sys.exit(main())
