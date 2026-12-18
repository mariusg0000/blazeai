#!/usr/bin/env python3
"""Token usage and API-equivalent cost from Claude Code JSONL transcripts.

WHAT: Sums input, cache write, cache read, and output tokens per model over
the given transcripts, optionally limited to a UTC time window, and prices
them with the table below.
HOW: Streamed responses repeat one message's usage on several lines, so lines
are deduplicated by message id (last line wins). Haiku 5.5 requests whose
prompt exceeds 100K tokens use its long-prompt rates.

Check PRICES against current pricing before each benchmark; record the
prices used in the benchmark's results.md.

Usage: usage.py FILE... [--since 2026-11-25T10:00:00Z] [--until ...]
"""
import argparse
import json
from collections import defaultdict

# $ per 1M tokens: input, output, cache read, cache write 5m, cache write 1h.
# Cache writes: 1.25x / 2x input. Haiku 5.5 cache read assumed at 5% of input,
# like Opus 5.5 and Sonnet 5.5 (not listed in the price table used).
PRICES = {
    "claude-opus-5-5": (4.0, 20.0, 0.20, 5.0, 8.0),
    "claude-sonnet-5-5": (2.0, 10.0, 0.10, 2.5, 4.0),
    "claude-haiku-5-5": (0.10, 0.50, 0.005, 0.125, 0.20),
}
HAIKU_LONG = (0.50, 2.50, 0.025, 0.625, 1.0)
FIELDS = ("requests", "input", "cache_write", "cache_read", "output", "cost")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("files", nargs="+")
    parser.add_argument("--since", default="")
    parser.add_argument("--until", default="9999")
    args = parser.parse_args()

    messages = {}
    for path in args.files:
        with open(path) as f:
            for line in f:
                entry = json.loads(line)
                message = entry.get("message")
                if not isinstance(message, dict) or "usage" not in message:
                    continue
                stamp = entry.get("timestamp", "")
                if not (args.since <= stamp <= args.until):
                    continue
                messages[message.get("id") or entry.get("uuid")] = (stamp, message)

    totals = defaultdict(lambda: dict.fromkeys(FIELDS, 0))
    stamps = []
    for stamp, message in messages.values():
        model = message.get("model", "?")
        usage = message["usage"]
        creation = usage.get("cache_creation") or {}
        write_5m = creation.get("ephemeral_5m_input_tokens", usage.get("cache_creation_input_tokens", 0))
        write_1h = creation.get("ephemeral_1h_input_tokens", 0)
        uncached = usage.get("input_tokens", 0)
        read = usage.get("cache_read_input_tokens", 0)
        out = usage.get("output_tokens", 0)
        prices = PRICES.get(model)
        if model == "claude-haiku-5-5" and uncached + read + write_5m + write_1h > 100_000:
            prices = HAIKU_LONG
        t = totals[model]
        t["requests"] += 1
        t["input"] += uncached
        t["cache_write"] += write_5m + write_1h
        t["cache_read"] += read
        t["output"] += out
        if prices:
            t["cost"] += (uncached * prices[0] + out * prices[1] + read * prices[2]
                          + write_5m * prices[3] + write_1h * prices[4]) / 1e6
        stamps.append(stamp)

    print(f"{'model':<20}" + "".join(f"{name:>13}" for name in FIELDS))
    for model, t in sorted(totals.items()):
        row = "".join(f"{t[name]:>13,}" for name in FIELDS[:-1])
        print(f"{model:<20}{row}{t['cost']:>13.4f}")
    if stamps:
        print(f"first {min(stamps)}  last {max(stamps)}")


if __name__ == "__main__":
    main()
