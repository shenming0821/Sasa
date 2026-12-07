#!/usr/bin/env python3
"""Executable checks for agent-facing repository text.

The goal is not to police prose style. These checks replace recurring prose
reminders with mechanical facts: links resolve, documented commands exist,
claimed regression tests exist, and the root instruction file stays within a
small context budget.
"""

from dataclasses import dataclass
import argparse
import json
import os
from pathlib import Path
import re
import sys


ROOT = Path(__file__).resolve().parents[2]

TEXT_PATTERNS = (
    "AGENTS.md",
    "CLAUDE.md",
    "CONTRIBUTING.md",
    "LESSONS.md",
    "README.md",
    "docs/**/*.md",
    ".github/**/*.md",
    "internal/**/README.md",
)

# Every entry is a rule that used to depend on memory/prose compliance.  The
# check name is intentionally stable because CI output and the ablation report
# refer to these identifiers.
REQUIRED_TEST_MARKERS = {
    "atomic-save-crash": (
        "internal/editor/crash_test.go",
        "TestAtomicWriteSurvivesProcessCrash",
    ),
    "catalog-write-crash": (
        "internal/storage/catalog_test.go",
        "TestCatalogWriteFailurePreservesCompleteEntry",
    ),
    "checkpoint-preserves-last-complete": (
        "internal/editor/crash_test.go",
        "TestCheckpointFailurePreservesLastCompleteEnvelope",
    ),
    "inline-code-background": (
        "internal/ui/inline_code_background_test.go",
        "TestInlineCodeBackgroundsMeetWithoutOverlap",
    ),
    "reading-position-disclosure": (
        "internal/ui/turn_process_test.go",
        "TestTurnProcessDisclosureRespectsScrollPosition",
    ),
    "task-worktree-linear-integration": (
        "scripts/test_task_worktree.py",
        "integrated",
    ),
}

MAX_ROOT_BYTES = 2500
MAX_LINKED_ONCE_BYTES = 12000


@dataclass(frozen=True)
class TextFile:
    path: Path
    relative: str
    data: bytes

    @property
    def size(self):
        return len(self.data)

    @property
    def lines(self):
        if not self.data:
            return 0
        return self.data.count(b"\n") + (0 if self.data.endswith(b"\n") else 1)

    @property
    def text(self):
        return self.data.decode("utf-8", errors="replace")


def discover(root=ROOT):
    paths = set()
    for pattern in TEXT_PATTERNS:
        paths.update(root.glob(pattern))
    result = []
    for path in sorted(paths):
        if not path.is_file() or path.is_symlink():
            continue
        if any(part in {".git", ".cache", "bin", "eval"} for part in path.relative_to(root).parts):
            continue
        result.append(TextFile(path, path.relative_to(root).as_posix(), path.read_bytes()))
    return result


def inventory(root=ROOT):
    return [
        {"path": item.relative, "bytes": item.size, "lines": item.lines}
        for item in discover(root)
    ]


def markdown_links(text):
    for match in re.finditer(r"\[[^\]]+\]\(([^)#\s]+)(?:#[^)\s]+)?\)", text):
        target = match.group(1)
        if "://" in target or target.startswith("mailto:"):
            continue
        yield target


def check_links(files):
    errors = []
    by_relative = {item.relative: item for item in files}
    for item in files:
        base = item.path.parent
        for target in markdown_links(item.text):
            decoded = target.replace("%20", " ")
            resolved = (base / decoded).resolve()
            try:
                resolved.relative_to(ROOT)
            except ValueError:
                errors.append(f"{item.relative}: link escapes repository: {target}")
                continue
            if not resolved.exists():
                errors.append(f"{item.relative}: broken markdown link: {target}")
        # Root CLAUDE.md is an import-style pointer, not Markdown prose.
    claude = by_relative.get("CLAUDE.md")
    if claude and claude.text.strip() not in {"@AGENTS.md", "AGENTS.md"}:
        errors.append("CLAUDE.md: must only point to AGENTS.md")
    return errors


def check_required_tests():
    errors = []
    for name, (relative, marker) in REQUIRED_TEST_MARKERS.items():
        path = ROOT / relative
        if not path.is_file():
            errors.append(f"{name}: required regression file missing: {relative}")
            continue
        if marker not in path.read_text(errors="replace"):
            errors.append(f"{name}: required regression marker missing: {relative}:{marker}")
    return errors


def check_root_budget(files):
    errors = []
    by_relative = {item.relative: item for item in files}
    root_doc = by_relative.get("AGENTS.md")
    if root_doc is None:
        return ["AGENTS.md: missing"]
    if root_doc.size > MAX_ROOT_BYTES:
        errors.append(
            f"AGENTS.md: {root_doc.size} bytes exceeds context budget {MAX_ROOT_BYTES}; "
            "move enforceable detail into scripts/tests"
        )
    seen = set()
    total = 0
    queue = [root_doc]
    while queue:
        item = queue.pop(0)
        if item.relative in seen:
            continue
        seen.add(item.relative)
        total += item.size
        for target in markdown_links(item.text):
            resolved = (item.path.parent / target).resolve()
            try:
                relative = resolved.relative_to(ROOT).as_posix()
            except ValueError:
                continue
            linked = by_relative.get(relative)
            if linked is not None:
                queue.append(linked)
    if total > MAX_LINKED_ONCE_BYTES:
        errors.append(
            f"AGENTS.md: transitive linked agent text is {total} bytes, exceeds {MAX_LINKED_ONCE_BYTES}"
        )
    return errors


def check_no_stale_task_references(files):
    errors = []
    stale = re.compile(r"\b\d{7}\b|TFS-\d{7}\b")
    for item in files:
        if item.relative.startswith("docs/verification/"):
            continue
        for number, line in enumerate(item.text.splitlines(), 1):
            if stale.search(line):
                errors.append(f"{item.relative}:{number}: stale external task identifier in durable guidance")
    return errors


def check_commands_exist(files):
    errors = []
    command_re = re.compile(r"`(\./scripts/[a-z0-9_-]+(?:\s+[a-zA-Z0-9_./=-]+)?)`")
    for item in files:
        for match in command_re.finditer(item.text):
            command = match.group(1).split()[0]
            if not (ROOT / command).exists():
                errors.append(f"{item.relative}: documented command does not exist: {command}")
    return errors


def run_checks(root=ROOT):
    files = discover(root)
    errors = []
    errors.extend(check_links(files))
    errors.extend(check_required_tests())
    errors.extend(check_root_budget(files))
    errors.extend(check_no_stale_task_references(files))
    errors.extend(check_commands_exist(files))
    return errors


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--inventory-json", type=Path, help="write markdown byte inventory")
    parser.add_argument("--check", action="store_true", help="fail when executable text checks fail")
    args = parser.parse_args()
    if args.inventory_json:
        args.inventory_json.parent.mkdir(parents=True, exist_ok=True)
        args.inventory_json.write_text(json.dumps(inventory(), ensure_ascii=False, indent=2) + "\n")
    errors = run_checks()
    if args.inventory_json or not args.check:
        print(json.dumps({"files": inventory(), "errors": errors}, ensure_ascii=False, indent=2))
    if args.check and errors:
        for error in errors:
            print(f"repo-text-check: {error}", file=sys.stderr)
        return 1
    if args.check:
        print(f"repo-text-check: ok ({len(discover())} files)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
