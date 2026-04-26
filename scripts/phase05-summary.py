#!/usr/bin/env python3
"""Summarize observed Linux trials without turning them into capacity claims."""
import json
import pathlib
import re
import sys

source = pathlib.Path(sys.argv[1])
text = source.read_text()
series = {
    "loop_ms": [float(x) for x in re.findall(r"mode=loop elapsed=([\d.]+)ms", text)],
    "memory_kill_ms": [float(x) for x in re.findall(r"mode=memory elapsed=([\d.]+)ms", text)],
    "healthy_compile_seconds": [float(x) for x in re.findall(r"healthy_compile=([\d.]+)s", text)],
}
for name, values in list(series.items()):
    if len(values) != 5:
        raise SystemExit(f"Expected five {name} trials, got {len(values)}")
    series[name + "_range"] = [min(values), max(values)]
series["observed_memory_peaks"] = [int(x) for x in re.findall(r"cause=memory oom_kills=\d+ peak=(\d+)", text)]
series["demo"] = [json.loads(line) for line in text.splitlines() if line.startswith("{")]
print(json.dumps(series, indent=2))
