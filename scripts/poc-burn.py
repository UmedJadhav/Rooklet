#!/usr/bin/env python3
"""Evaluate explicit local synthetic samples; insufficient coverage is unknown."""
import argparse
import json
import time


def evaluate(samples, now):
    windows = {}
    for seconds in [300, 1800, 3600, 21600]:
        selected = sorted((s for s in samples if now - seconds < s["time"] <= now), key=lambda s: s["time"])
        # Intended probe cadence is <=60s; gaps and stale tails are unknown.
        times = [now - seconds] + [s["time"] for s in selected] + [now]
        covered = bool(selected) and max(b - a for a, b in zip(times, times[1:])) <= 90
        bad = sum(s["good"] is False for s in selected)
        windows[seconds] = {"samples": len(selected), "bad": bad,
                            "burn": bad / len(selected) / 0.001 if selected else None,
                            "covered": covered}
    alerts = []
    for long, short, threshold, name in [(3600, 300, 14.4, "fast"), (21600, 1800, 6, "slow")]:
        if all(windows[w]["covered"] and windows[w]["burn"] >= threshold for w in [long, short]):
            alerts.append(name)
    return {"windows": windows, "alerts": alerts,
            "coverage": "complete" if all(w["covered"] for w in windows.values()) else "insufficient"}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("samples")
    a = parser.parse_args()
    # One bounded six-hour file at <=1Hz; no unbounded telemetry ingestion.
    with open(a.samples) as f:
        data = f.read(8 * 1024 * 1024 + 1)
    if len(data) > 8 * 1024 * 1024:
        parser.error("sample file exceeds 8 MiB; rotate it")
    samples = [json.loads(line) for line in data.splitlines()]
    for s in samples:
        if type(s.get("good")) is not bool or type(s.get("time")) not in (int, float):
            parser.error("expected numeric time and boolean good")
    print(json.dumps(evaluate(samples, time.time()), sort_keys=True))


if __name__ == "__main__":
    main()
