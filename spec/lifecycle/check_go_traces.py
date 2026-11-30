#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Check observed Go boot traces for a matching execution of MachineLifecycle.

TLC reaches TraceNotReached's violation only after matching every observation.
That particular counterexample is a positive witness. Exhaustion is rejection;
parser errors, other violations, and timeouts are failures, never acceptance.
"""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

SCENARIOS = (
    "start", "before-completion", "after-completion", "newer-selection",
    "exit-after-completion",
)
FIELDS = {
    "boundary", "state", "phase", "generation", "process", "intent", "original",
    "setting", "reserved", "blocked", "daemon", "client",
}


def normalize(observations):
    """Preserve identity equality across samples; no lifecycle rules live here."""
    ids = {"intent": {}, "generation": {}, "setting": {}}

    def identity(kind, value):
        if not isinstance(value, str):
            raise ValueError(f"{kind} identity must be a string")
        if not value:
            return 0
        return ids[kind].setdefault(value, len(ids[kind]) + 1)

    result = []
    for observed in observations:
        if set(observed) != FIELDS:
            raise ValueError("observation has missing or unknown fields")
        row = {key: observed[key] for key in (
            "state", "phase", "process", "blocked", "daemon", "client",
        )}
        for key in ("blocked", "daemon", "client"):
            if type(row[key]) is not bool:
                raise ValueError(f"{key} must be boolean")
        for key, kind in (
            ("generation", "generation"), ("intent", "intent"),
            ("original", "generation"), ("setting", "setting"),
            ("reserved", "setting"),
        ):
            row[key] = identity(kind, observed[key])
        result.append(row)
    if len(result) < 2:
        raise ValueError("a trace requires at least two observations")
    return result, ids


def tla(value):
    if isinstance(value, bool):
        return "TRUE" if value else "FALSE"
    if isinstance(value, str):
        # All exported text is constrained to simple enum names by the model.
        if not value or not all(c.isascii() and (c.isalnum() or c in "-_") for c in value):
            raise ValueError(f"unsupported enum string: {value!r}")
        return json.dumps(value)
    if isinstance(value, int):
        return str(value)
    if isinstance(value, dict):
        return "[" + ", ".join(f"{key} |-> {tla(item)}" for key, item in value.items()) + "]"
    if isinstance(value, list):
        return "<<\n" + ",\n".join(tla(item) for item in value) + "\n>>"
    raise ValueError(f"unsupported TLA+ value: {type(value).__name__}")


def check_trace(source, jar, output, name, observations, timeout):
    rows, identities = normalize(observations)
    directory = output / name
    directory.mkdir()
    for module in ("MachineLifecycle.tla", "TraceConformance.tla"):
        shutil.copyfile(source / module, directory / module)
    (directory / "GoTrace.tla").write_text(
        "---- MODULE GoTrace ----\nEXTENDS TraceConformance\n"
        + "RecordedObservations == " + tla(rows) + "\n====\n"
    )
    # The same safety checks run alongside the reachability query.
    config = (source / "MachineLifecycle.cfg").read_text()
    config = config.replace("SPECIFICATION Spec", "SPECIFICATION TraceSpec")
    config = config.replace("MaxIntent = 2", f"MaxIntent = {max(1, len(identities['intent']))}")
    config = config.replace("MaxGeneration = 2", f"MaxGeneration = {max(1, len(identities['generation']))}")
    config = config.replace("MaxSetting = 2", f"MaxSetting = {max(1, len(identities['setting']))}")
    config += "\nCONSTANT Observations <- RecordedObservations\nINVARIANT TraceNotReached\n"
    (directory / "GoTrace.cfg").write_text(config)
    run = subprocess.run(
        ["java", "-XX:+UseParallelGC", "-Xmx1g", "-cp", str(jar), "tlc2.TLC",
         "-workers", "1", "-metadir", str(directory / "states"),
         "-config", "GoTrace.cfg", "GoTrace.tla"],
        cwd=directory, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        timeout=timeout, check=False,
    )
    (directory / "tlc.log").write_text(run.stdout)
    if run.returncode == 12 and "Invariant TraceNotReached is violated." in run.stdout:
        return True
    if run.returncode == 0 and "Model checking completed. No error has been found." in run.stdout:
        return False
    raise RuntimeError(f"TLC failed for {name}; see {directory / 'tlc.log'}\n{run.stdout}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tools-jar", required=True, type=Path)
    parser.add_argument("--output", type=Path, help="new directory for traces and TLC logs")
    parser.add_argument("--timeout", type=int, default=120, help="seconds per TLC invocation")
    args = parser.parse_args()
    jar = args.tools_jar.resolve(strict=True)
    source = Path(__file__).resolve().parent
    root = source.parent.parent
    output = args.output.resolve() if args.output else Path(tempfile.mkdtemp(prefix="vmctl-go-tla-"))
    if args.output:
        output.mkdir(parents=True, exist_ok=False)
    trace_dir = output / "observations"
    print(f"Artifacts: {output}", flush=True)
    env = dict(os.environ, VM_LIFECYCLE_TRACE_DIR=str(trace_dir))
    subprocess.run(
        ["go", "test", "-tags", "recoverytest", "./internal/lifecycle",
         "-run", "^TestMachineBootModelTraces$", "-count=1", "-timeout", "2m"],
        cwd=root, env=env, check=True, timeout=180,
    )
    traces = {name: json.loads((trace_dir / f"{name}.json").read_text()) for name in SCENARIOS}
    for name, observations in traces.items():
        if not check_trace(source, jar, output, name, observations, args.timeout):
            raise RuntimeError(f"Go trace {name} has no matching model execution; see {output / name}")
        print(f"PASS {name}: {len(observations)} observations matched", flush=True)

    # Negative controls mutate REAL traces so the bridge cannot silently pass
    # when it stops checking identity equality, selection preservation, or order.
    bad_selection = json.loads(json.dumps(traces["newer-selection"]))
    for row in bad_selection:
        if row["state"] == "running" and row["intent"] == "":
            row["setting"] = ""
    bad_generation = json.loads(json.dumps(traces["before-completion"]))
    for row in bad_generation:
        if row["state"] == "running":
            row["generation"] = "unlaunched-generation"
    bad_order = json.loads(json.dumps(traces["start"]))
    launch = next(i for i, row in enumerate(bad_order) if row["process"] == "executing")
    bad_order[launch]["phase"] = "prepared"
    for name, trace in (
        ("reject-consumed-newer-selection", bad_selection),
        ("reject-unlaunched-generation", bad_generation),
        ("reject-execution-before-launching", bad_order),
    ):
        if check_trace(source, jar, output, name, trace, args.timeout):
            raise RuntimeError(f"negative control {name} unexpectedly matched the model")
        print(f"PASS {name}: invalid trace rejected", flush=True)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"ERROR: {error}", file=sys.stderr)
        sys.exit(1)
