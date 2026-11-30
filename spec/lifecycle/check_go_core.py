#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Explore the production Go boot core and check its reachable graph with TLC."""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


def identity(value, prefix):
    if value == "":
        return 0
    if value not in (prefix + "1", prefix + "2"):
        raise ValueError(f"unsupported bounded identity: {value!r}")
    return int(value[1:])


def row(world):
    saved = world["Saved"]
    return [
        {"stopped": 0, "running": 1, "frozen": 2}[saved["State"]],
        {"": 0, "prepared": 1, "launching": 2, "running": 3, "cleaning": 4, "orphaned": 5}[saved["Phase"]],
        identity(saved["Generation"], "g"), identity(saved["Intent"], "i"),
        identity(saved["Original"], "g"), identity(saved["Reserved"], "s"),
        {"": 0, "once": 1, "persistent": 2}[saved["Lifetime"]],
        {"": 0, "disk": 1, "network": 2, "media": 3}[saved["Source"]],
        identity(saved["Setting"], "s"),
        {"": 0, "once": 1, "persistent": 2}[saved["SettingLifetime"]],
        {"": 0, "disk": 1, "network": 2, "media": 3}[saved["SettingSource"]],
        {"absent": 0, "paused": 1, "executing": 2}[world["Process"]["State"]],
        identity(world["Process"]["Generation"], "g"),
        world["Completed"], world["Cancelled"], world["Consumed"],
        world["Daemon"], world["Client"],
        identity(world["Ticket"]["Intent"], "i"),
        identity(world["Ticket"]["Generation"], "g"), saved["Force"],
    ]


def literal(value):
    if type(value) is bool:
        return "TRUE" if value else "FALSE"
    if type(value) is int and 0 <= value <= 5:
        return str(value)
    raise ValueError(f"unsupported graph scalar: {value!r}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tools-jar", required=True, type=Path)
    parser.add_argument("--output", type=Path, help="new directory for the graph and TLC logs")
    parser.add_argument("--timeout", type=int, default=180, help="TLC timeout in seconds")
    args = parser.parse_args()
    source = Path(__file__).resolve().parent
    jar = args.tools_jar.resolve(strict=True)
    output = args.output.resolve() if args.output else Path(tempfile.mkdtemp(prefix="vmctl-core-tlc-"))
    if args.output:
        output.mkdir(parents=True, exist_ok=False)
    graph_file = output / "go-core.json"
    print(f"Artifacts: {output}", flush=True)
    subprocess.run(
        ["go", "test", "./internal/lifecycle", "-run", "^TestBootCoreExhaustive$",
         "-v", "-count=1", "-timeout", "2m"], cwd=source.parent.parent,
        env=dict(os.environ, VM_BOOT_CORE_GRAPH=str(graph_file)), check=True, timeout=150,
    )
    graph = json.loads(graph_file.read_text())
    if graph["version"] != 1 or not graph["states"] or len(graph["states"]) != len(graph["next"]):
        raise ValueError("unsupported or incomplete Go graph")
    states = graph["states"]
    adjacency = []
    for successors in graph["next"]:
        destinations = sorted(set(successors or []))
        if any(type(index) is not int or not 1 <= index <= len(states) for index in destinations):
            raise ValueError("graph edge has an invalid destination")
        adjacency.append("{" + ",".join(map(str, destinations)) + "}")
    # Operator overrides are evaluated repeatedly by TLC. Initialize immutable
    # tables once before workers start, using TLC's documented value slots.
    # There are no subsequent writes to these slots or to the exported graph.
    data = "---- MODULE GoCoreData ----\nEXTENDS CoreGraph, TLC\nASSUME TLCSet(1, <<\n"
    data += ",\n".join("<<" + ",".join(literal(value) for value in row(state)) + ">>" for state in states)
    data += "\n>>) /\\ TLCSet(2, <<\n" + ",\n".join(adjacency) + "\n>>)\n"
    data += "====\n"
    (output / "GoCoreData.tla").write_text(data)
    for name in ("CoreGraph.tla", "CoreGraph.cfg"):
        shutil.copyfile(source / name, output / name)
    command = ["java", "-XX:+UseParallelGC", "-Xmx3g", "-cp", str(jar), "tlc2.TLC",
               "-workers", "1", "-metadir", str(output / "states"),
               "-config", "CoreGraph.cfg", "GoCoreData.tla"]
    log_path = output / "tlc.log"
    try:
        with log_path.open("w") as log:
            result = subprocess.run(command, cwd=output, stdout=log,
                                    stderr=subprocess.STDOUT, text=True, timeout=args.timeout, check=False)
    except subprocess.TimeoutExpired as error:
        raise RuntimeError(f"TLC timed out; see {log_path}") from error
    result_text = log_path.read_text()
    if result.returncode != 0 or "Model checking completed. No error has been found." not in result_text:
        raise RuntimeError(f"TLC failed; see {log_path}\n{result_text}")
    print(f"PASS: TLC checked the graph of {len(states)} Go states and {sum(len(set(items or [])) for items in graph['next'])} distinct edges", flush=True)
    for line in result_text.splitlines():
        if "distinct states found" in line or "Finished in" in line:
            print(line)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"ERROR: {error}", file=sys.stderr)
        sys.exit(1)
