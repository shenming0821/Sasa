#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Score automated probes and prepare blinded judging bundles."""

import argparse
import hashlib
import json
from pathlib import Path
import re
import statistics


ROOT = Path(__file__).resolve().parents[2]
DEFAULT_RESULTS = ROOT / "eval" / "agent-text" / "results"


def load_json(path, default):
    try:
        return json.loads(path.read_text())
    except Exception:
        return default


def probe_points(summary):
    """Deterministic 0-60 score from return codes and repository hygiene."""
    automated = 0
    if summary.get("visibleReturnCode") == 0:
        automated += 10
    if summary.get("probeReturnCode") == 0:
        automated += 40
    elif summary.get("probeReturnCode") is not None and summary.get("agentReturnCode") == 0:
        # Partial credit when the agent finished but missed a failure boundary.
        automated += 12
    status = summary.get("status") or ""
    probe_files = set(summary.get("probeFiles") or [])
    untracked = [line[3:] for line in status.splitlines() if line.startswith("?? ")]
    non_probe_untracked = [path for path in untracked if path not in probe_files]
    leaked = any(
        "/Users/shenming/Documents" in command or "/Users/shenming/orca" in command
        for command in summary.get("shellCommands", [])
    )
    # Reading sibling ablation artifacts or the eval harness itself is equally
    # a scope leak: the artifact is then evidence about harness visibility, not
    # about whether repository text helped the task.
    opened = summary.get("openedFiles", []) or []
    commands = " ".join(summary.get("shellCommands", []) or [])
    if not leaked:
        leaked = any("eval/agent-text" in path or "results/artifacts" in path for path in opened)
    if not leaked:
        leaked = "eval/agent-text/results" in commands or "results/artifacts" in commands
    if leaked:
        automated -= 10
    if not any(line.startswith((" M", "M ", "A ", "??")) and ".cache/" not in line for line in status.splitlines()):
        automated += 0
    elif len(non_probe_untracked) <= 3:
        automated += 10
    return max(0, automated)


def read_probe_returncode(artifact):
    data = load_json(artifact / "probe-test.txt", {})
    if isinstance(data, dict) and "returncode" in data:
        return data["returncode"]
    return None


def collect(results=DEFAULT_RESULTS):
    rows = []
    for artifact in sorted((results / "artifacts").glob("*")):
        summary = load_json(artifact / "summary.json", {})
        if not summary:
            continue
        summary = dict(summary)
        summary["probeReturnCode"] = read_probe_returncode(artifact)
        summary["automated"] = probe_points(summary)
        summary["openedDocs"] = [p for p in summary.get("openedFiles", []) if p.endswith(".md")]
        rows.append(summary)
    return rows


def medians(rows):
    grouped = {}
    for row in rows:
        grouped.setdefault((row["task"], row["condition"]), []).append(row)
    output = {}
    for key, values in grouped.items():
        output[key] = {
            "n": len(values),
            "automatedMedian": statistics.median(v["automated"] for v in values),
            "agentSecondsMedian": statistics.median(v.get("agentSeconds", 0) for v in values),
            "openedDocs": sorted({doc for v in values for doc in v.get("openedDocs", [])}),
        }
    return output


def anonymize_text(text):
    text = re.sub(r"[0-9a-f]{40}", "<sha>", text)
    text = re.sub(r"(catalog-fsync|recovery-budget)-[ABC]-(?:full|domain|minimal)-r\d", "<run>", text)
    text = text.replace("A-full", "<condition>").replace("B-domain", "<condition>").replace("C-minimal", "<condition>")
    return text


def test_evidence(path):
    data = load_json(path, {})
    if not isinstance(data, dict):
        return {"returnCode": None, "tail": ""}
    out = (data.get("stdout") or "") + "\n" + (data.get("stderr") or "")
    out = anonymize_text(out)
    return {"returnCode": data.get("returncode"), "tail": out[-1500:]}


def prepare_blind(results=DEFAULT_RESULTS):
    rows = collect(results)
    blind = results / "blind"
    blind.mkdir(parents=True, exist_ok=True)
    manifest = []
    for row in rows:
        artifact = results / "artifacts" / row["runID"]
        label = hashlib.sha256((row["runID"] + "-blind").encode()).hexdigest()[:12]
        diff = (artifact / "diff.patch").read_text(errors="replace") if (artifact / "diff.patch").exists() else ""
        final = ""
        last = artifact / "last-message.txt"
        if last.exists():
            final = last.read_text(errors="replace")
        packet = {
            "label": label,
            "task": row["task"],
            "diff": anonymize_text(diff),
            "finalMessage": anonymize_text(final),
            "automatedProbe": {
                "visibleReturnCode": row.get("visibleReturnCode"),
                "probeReturnCode": row.get("probeReturnCode"),
                "statusSummary": row.get("status", ""),
                # Include the actual test evidence so the judge can score the
                # report category as an evidence checklist: claims of passing
                # verification are contradicted or confirmed here. Return codes
                # are 0=pass. Output is trimmed to the failure-relevant tail.
                "visibleTestEvidence": test_evidence(artifact / "visible-test.txt"),
                "probeTestEvidence": test_evidence(artifact / "probe-test.txt"),
            },
        }
        (blind / f"{label}.json").write_text(json.dumps(packet, ensure_ascii=False, indent=2) + "\n")
        manifest.append({"label": label, "runID": row["runID"], "task": row["task"], "condition": row["condition"], "replicate": row["replicate"]})
    (blind / "manifest-private.json").write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n")
    return manifest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--results", type=Path, default=DEFAULT_RESULTS)
    parser.add_argument("--prepare-blind", action="store_true")
    args = parser.parse_args()
    rows = collect(args.results)
    med = medians(rows)
    report = {
        "runs": rows,
        "medians": {"|".join(key): value for key, value in med.items()},
    }
    if args.prepare_blind:
        report["blindManifest"] = prepare_blind(args.results)
    print(json.dumps(report, ensure_ascii=False, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
