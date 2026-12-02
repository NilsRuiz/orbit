#!/usr/bin/env python3
"""Writes every PromQL query of Orbit's Grafana dashboards as a recording rule, so that
`promtool check rules` validates them offline: a typo fails `make verify-slo` and CI
instead of leaving an empty panel.

    dashboard-queries.py <dashboards dir> <output rules file>
"""
import json
import pathlib
import sys


def queries(panels):
    for p in panels:
        yield from queries(p.get("panels", []))  # rows
        for t in p.get("targets", []):
            if t.get("expr"):
                yield p.get("title", ""), t["expr"]


def main(src, out):
    lines = ["groups:"]
    n = 0
    for f in sorted(pathlib.Path(src).glob("*.json")):
        d = json.loads(f.read_text())
        lines += [f"  - name: dashboard-{f.stem}", "    rules:"]
        for title, expr in queries(d["panels"]):
            n += 1
            lines += [f"      - record: dashboard:query_{n}",
                      f"        # {d['uid']}: {title}",
                      "        expr: " + json.dumps(expr)]
    pathlib.Path(out).write_text("\n".join(lines) + "\n")
    print(f"{n} dashboard queries")


if __name__ == "__main__":
    main(*sys.argv[1:3])
