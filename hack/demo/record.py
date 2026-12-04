#!/usr/bin/env python3
"""Films one rollout for the README's demo GIFs: the terminal view and Grafana, side by side.

    GRAFANA_PASSWORD=… hack/demo/record.py --version 1.4.0 --name cross-cloud

Then merge the release's pull request: the recording waits for Flux to apply it, follows
the rollout to Succeeded or Halted, and keeps filming --hold seconds more so Grafana
(scraped every 30 s) catches up. hack/demo/compose-gif.sh turns the result into the GIF.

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
from pathlib import Path

from playwright.sync_api import sync_playwright

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
TERM_SIZE = {"width": 840, "height": 720}
GRAFANA_SIZE = {"width": 860, "height": 720}
TTYD_PORT, GRAFANA_PORT = 7681, 3000
# Catppuccin Mocha, as dashboard.py's colours expect.
TTYD_THEME = {"background": "#1e1e2e", "foreground": "#cdd6f4", "cursor": "#1e1e2e"}


def log(msg: str) -> None:
    print(f"[record {time.strftime('%H:%M:%S')}] {msg}", file=sys.stderr, flush=True)


def wait_port(port: int, timeout: float = 30) -> None:
    end = time.time() + timeout
    while time.time() < end:
        with socket.socket() as s:
            if s.connect_ex(("127.0.0.1", port)) == 0:
                return
        time.sleep(0.3)
    raise RuntimeError(f"nothing listens on 127.0.0.1:{port} after {timeout:.0f}s")


def rollout(ctx: str) -> dict:
    res = subprocess.run(["kubectl", "--context", ctx, "get", "rollout", "payload", "-o", "json"],
                         capture_output=True, text=True, timeout=15)
    return json.loads(res.stdout) if res.returncode == 0 else {}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--version", required=True, help="the release being recorded, e.g. 1.4.0")
    ap.add_argument("--name", required=True, help="recording name, e.g. cross-cloud (output directory)")
    ap.add_argument("--hold", type=int, default=45, help="seconds filmed after the rollout ends (default 45)")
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
    procs = [subprocess.Popen(
        ["ttyd", "--port", str(TTYD_PORT), "--interface", "127.0.0.1", "--once",
         "-t", "fontSize=14", "-t", "fontFamily=DejaVu Sans Mono, monospace",
         "-t", f"theme={json.dumps(TTYD_THEME)}", "-t", "disableLeaveAlert=true", "-t", "disableResizeOverlay=true",
         sys.executable, str(HERE / "dashboard.py"), "--watch", args.version],
        env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)]
    grafana = os.environ.get("GRAFANA_URL")
    if not grafana:
        procs.append(subprocess.Popen(
            ["kubectl", "--context", ctx, "-n", "monitoring", "port-forward",
             "svc/kube-prometheus-stack-grafana", f"{GRAFANA_PORT}:80"],
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))
        grafana = f"http://127.0.0.1:{GRAFANA_PORT}"
    meta: dict = {"version": args.version, "hub": ctx}
    try:
        wait_port(TTYD_PORT)
        if grafana.startswith("http://127.0.0.1"):
            wait_port(GRAFANA_PORT)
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
            gpage.goto(f"{grafana}/d/orbit-demo/orbit-demo?kiosk&theme=dark&refresh=5s&from=now-15m&to=now")
            pages["terminal"][1].goto(f"http://127.0.0.1:{TTYD_PORT}/")
            meta["t_ready"] = time.time()
            log(f"filming: merge the pull request releasing {args.version} now")

            deadline = time.time() + args.timeout
            while time.time() < deadline:
                ro = rollout(ctx)
                spec, st = ro.get("spec", {}), ro.get("status", {})
                if "t_start" not in meta and spec.get("targetVersion") == args.version:
                    meta["t_start"] = time.time()
                    log(f"Flux applied {args.version}: the rollout starts")
                if st.get("targetVersion") == args.version and st.get("phase") in ("Succeeded", "Halted"):
                    meta.setdefault("t_end", time.time())
                    meta["phase"] = st["phase"]
                    if time.time() - meta["t_end"] >= args.hold:
                        break
                    if time.time() - meta["t_end"] < 3:
                        log(f"rollout {st['phase']}: filming {args.hold}s more for Grafana")
                time.sleep(2)
            else:
                raise RuntimeError(f"no end of the rollout to {args.version} within {args.timeout}s")
            meta["t_stop"] = time.time()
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
