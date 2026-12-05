#!/usr/bin/env python3
"""Films one rollout for the README's demo GIFs: the terminal view and Grafana, side by side.

    GRAFANA_PASSWORD=… hack/demo/record.py --version 1.4.0 --name cross-cloud

Then merge the release's pull request: the recording waits for Flux to apply it, follows
the rollout to Succeeded or Halted, and keeps filming until the hub's Prometheus has the
outcome, the "Node updates by outcome" bar included (a counter's increase: two scrapes, 30 s
apart, after the change), plus one Grafana refresh, so Grafana's side ends up to date.
Along the way it notes the key moments and words the GIF's texts (dashboard.py: the
opening message, a subtitle per moment, the verdict) in meta.json; hack/demo/compose-gif.sh
turns the result into the GIF.

Both pages are filmed by one headless Chromium (Playwright), in real time, on one clock:
  - the terminal: hack/demo/dashboard.py served by ttyd, read-only;
  - Grafana: the Orbit / Demo dashboard in kiosk mode, through a kubectl port-forward
    (or GRAFANA_URL).
GRAFANA_PASSWORD is read from the environment and never printed or written. Nothing here
changes the cluster: the release is the pull request you merge.
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import socket
import subprocess
import sys
import time
import urllib.parse
from pathlib import Path

from playwright.sync_api import sync_playwright

import dashboard  # the GIF's texts, worded as the terminal view words them

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
TERM_SIZE = {"width": 840, "height": 720}
GRAFANA_SIZE = {"width": 860, "height": 720}
PROMETHEUS_QUERY = "/api/v1/namespaces/monitoring/services/kube-prometheus-stack-prometheus:9090/proxy/api/v1/query"
# Once Prometheus has the outcome: one Grafana refresh (5 s) and a few seconds to read it.
GRAFANA_LINGER = 15
# Catppuccin Mocha, as dashboard.py's colours expect.
TTYD_THEME = {"background": "#1e1e2e", "foreground": "#cdd6f4", "cursor": "#1e1e2e"}


def log(msg: str) -> None:
    print(f"[record {time.strftime('%H:%M:%S')}] {msg}", file=sys.stderr, flush=True)


def free_port() -> int:
    """A port nothing listens on. Never a fixed one: another local service may hold it
    (Ubuntu's ttyd package starts a login terminal on 7681)."""
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def start(name: str, cmd: list[str], port: int, out: Path, env: dict | None = None,
          timeout: float = 30) -> subprocess.Popen:
    """Starts a local server and waits until *it* listens on port. Its output goes to
    out/<name>.log, quoted if it exits first."""
    logfile = out / f"{name}.log"
    with logfile.open("w") as errors:
        proc = subprocess.Popen(cmd, env=env, stdout=subprocess.DEVNULL, stderr=errors)
    end = time.time() + timeout
    while time.time() < end:
        if proc.poll() is not None:
            tail = "\n".join(logfile.read_text().splitlines()[-5:])
            raise RuntimeError(f"{name} exited ({proc.returncode}):\n{tail}")
        with socket.socket() as s:
            if s.connect_ex(("127.0.0.1", port)) == 0:
                return proc
        time.sleep(0.3)
    proc.terminate()
    raise RuntimeError(f"{name} does not listen on 127.0.0.1:{port} after {timeout:.0f}s (see {logfile})")


def prometheus_has(ctx: str, query: str) -> bool:
    """Whether the hub's Prometheus returns a series for query (through the API server)."""
    url = f"{PROMETHEUS_QUERY}?{urllib.parse.urlencode({'query': query})}"
    res = subprocess.run(["kubectl", "--context", ctx, "get", "--raw", url],
                         capture_output=True, text=True, timeout=15)
    try:
        return bool(json.loads(res.stdout)["data"]["result"])
    except (json.JSONDecodeError, KeyError, TypeError):
        return False


def edgenodes(ctx: str) -> list[dict]:
    res = subprocess.run(["kubectl", "--context", ctx, "get", "edgenodes", "-o", "json"],
                         capture_output=True, text=True, timeout=15)
    return json.loads(res.stdout).get("items", []) if res.returncode == 0 else []


def rollout(ctx: str) -> dict:
    res = subprocess.run(["kubectl", "--context", ctx, "get", "rollout", "payload", "-o", "json"],
                         capture_output=True, text=True, timeout=15)
    return json.loads(res.stdout) if res.returncode == 0 else {}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--version", required=True, help="the release being recorded, e.g. 1.4.0")
    ap.add_argument("--name", required=True, help="recording name, e.g. cross-cloud (output directory)")
    ap.add_argument("--hold", type=int, default=150,
                    help="at most this many seconds filmed after the rollout ends, waiting for "
                         "Prometheus to have the outcome (default 150)")
    ap.add_argument("--timeout", type=int, default=1200, help="give up after this many seconds (default 1200)")
    args = ap.parse_args()

    password = os.environ.get("GRAFANA_PASSWORD")
    if not password:
        sys.exit("GRAFANA_PASSWORD is not set (hack/demo/README.md)")
    for tool in ("ttyd", "kubectl"):
        if not shutil.which(tool):
            sys.exit(f"{tool} not found (hack/demo/README.md)")
    ctx = os.environ.get("HUB_CONTEXT") or subprocess.run(
        ["kubectl", "config", "current-context"], capture_output=True, text=True, check=True).stdout.strip()
    out = ROOT / ".cache" / "demo" / f"{args.name}-{time.strftime('%Y%m%d-%H%M%S')}"
    out.mkdir(parents=True)
    log(f"hub {ctx}, recording to {out}")

    env = {**os.environ, "HUB_CONTEXT": ctx}
    env.pop("GRAFANA_PASSWORD")  # the terminal side never needs it
    meta: dict = {"version": args.version, "hub": ctx}
    procs: list[subprocess.Popen] = []
    try:
        ttyd_port = free_port()
        procs.append(start("ttyd", [
            "ttyd", "--port", str(ttyd_port), "--interface", "127.0.0.1", "--once",
            "-t", "fontSize=16", "-t", "fontFamily=DejaVu Sans Mono, monospace",
            "-t", f"theme={json.dumps(TTYD_THEME)}", "-t", "disableLeaveAlert=true",
            "-t", "disableResizeOverlay=true",
            sys.executable, str(HERE / "dashboard.py"), "--watch", args.version], ttyd_port, out, env))
        grafana = os.environ.get("GRAFANA_URL")
        if not grafana:
            gport = free_port()
            procs.append(start("port-forward", [
                "kubectl", "--context", ctx, "-n", "monitoring", "port-forward",
                "svc/kube-prometheus-stack-grafana", f"{gport}:80"], gport, out))
            grafana = f"http://127.0.0.1:{gport}"
        with sync_playwright() as pw:
            browser = pw.chromium.launch()
            pages = {}
            for side, size in (("terminal", TERM_SIZE), ("grafana", GRAFANA_SIZE)):
                ctx_b = browser.new_context(viewport=size, color_scheme="dark",
                                            record_video_dir=str(out / side), record_video_size=size)
                meta[side] = {"t0": time.time()}  # the video starts with the page
                pages[side] = (ctx_b, ctx_b.new_page())

            gctx, gpage = pages["grafana"]
            login = gctx.request.post(f"{grafana}/login", data={"user": os.environ.get("GRAFANA_USER", "admin"),
                                                                "password": password})
            if not login.ok:
                raise RuntimeError(f"Grafana login failed: HTTP {login.status}")
            gpage.goto(f"{grafana}/d/orbit-demo/orbit-demo?kiosk&_dash.hideTimePicker&_dash.hideVariables&theme=dark&refresh=5s&from=now-5m&to=now")
            pages["terminal"][1].goto(f"http://127.0.0.1:{ttyd_port}/")
            meta["t_ready"] = time.time()
            log(f"filming: merge the pull request releasing {args.version} now")

            deadline = time.time() + args.timeout
            # Key moments, where compose-gif.sh pauses the GIF and changes its subtitle: the
            # release applied (the merged pull request), then each change of the run's phase or
            # wave. A moment's caption follows the hub until the next one: the canary's
            # satellite is named once the operator dispatched to it.
            meta["moments"], last, nodes = [], None, []
            # The version the hub targets before the release: any other one is a typo away
            # from the one awaited (6.6.6. for 6.6.6), said at once rather than at the timeout.
            before, warned = rollout(ctx).get("spec", {}).get("targetVersion"), None
            while time.time() < deadline:
                ro = rollout(ctx)
                spec, st = ro.get("spec", {}), ro.get("status", {})
                nodes = edgenodes(ctx) if "t_start" in meta or spec.get("targetVersion") == args.version else nodes
                seen = spec.get("targetVersion")
                if "t_start" not in meta and seen not in (before, args.version, warned):
                    warned = seen
                    log(f"the hub now targets {seen!r}, not {args.version!r}: still waiting for "
                        f"{args.version}. Wrong version released? Ctrl-C and record --version {seen}")
                if "t_start" not in meta and seen == args.version:
                    meta["t_start"] = time.time()
                    # Worded on the spec alone: the operator may already be at the canary.
                    meta["moments"].append({"t": meta["t_start"], "what": "release applied",
                                            "caption": dashboard.caption(args.version, {"spec": spec}, nodes)})
                    log(f"Flux applied {args.version}: the rollout starts")
                if st.get("targetVersion") == args.version and (st.get("phase"), st.get("currentWave")) != last:
                    last = (st.get("phase"), st.get("currentWave"))
                    if last[0] and "t_start" in meta:
                        meta["moments"].append({"t": time.time(), "what": f"{last[0]}, wave index {last[1]}"})
                if meta["moments"] and meta["moments"][-1]["what"] != "release applied" and ro:
                    meta["moments"][-1]["caption"] = dashboard.caption(args.version, ro, nodes)
                if st.get("targetVersion") == args.version and st.get("phase") in ("Succeeded", "Halted"):
                    if "t_end" not in meta:
                        meta["t_end"], meta["phase"] = time.time(), st["phase"]
                        log(f"rollout {st['phase']}: filming until Prometheus has it, for Grafana")
                    # Grafana lags the hub: film until Prometheus holds the outcome, its bar
                    # included, then one Grafana refresh more. --hold caps the wait.
                    if "t_metrics" not in meta and all(
                            prometheus_has(ctx, q) for q in dashboard.outcome_queries(args.version, meta["phase"])):
                        meta["t_metrics"] = time.time()
                        log(f"Prometheus has it, {meta['t_metrics'] - meta['t_end']:.0f}s after the hub: "
                            f"{GRAFANA_LINGER}s more")
                    if "t_metrics" in meta and time.time() - meta["t_metrics"] >= GRAFANA_LINGER:
                        break
                    if time.time() - meta["t_end"] >= args.hold:
                        log(f"Prometheus still lacks the outcome after {args.hold}s: Grafana may lag in the GIF")
                        break
                time.sleep(2)
            else:
                raise RuntimeError(f"no end of the rollout to {args.version} within {args.timeout}s")
            meta["t_stop"] = time.time()
            # The opening message and the closing verdict, now that the outcome is known.
            headline, subline = dashboard.opening(args.version, meta["phase"], nodes)
            big, sub = dashboard.verdict(args.version, ro, nodes)
            meta["texts"] = {"headline": headline, "subline": subline, "verdict": big, "verdict_sub": sub}
            meta["nodes"] = len(nodes)
            for side, (bctx, page) in pages.items():
                bctx.close()  # writes the video
                meta[side]["video"] = str(Path(page.video.path()).relative_to(out))
            browser.close()
    finally:
        for p in procs:
            p.terminate()
        (out / "meta.json").write_text(json.dumps(meta, indent=2) + "\n")
    log(f"done: hack/demo/compose-gif.sh {out.relative_to(ROOT)} docs/images/demo/{args.name}.gif")
    return 0


if __name__ == "__main__":
    sys.exit(main())
