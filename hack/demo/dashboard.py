#!/usr/bin/env python3
"""Live terminal view of a rollout on the hub, for the README's demo GIFs (hack/demo/README.md).

    hack/demo/dashboard.py --watch 1.4.0     redraws every 2 s until Ctrl-C
    hack/demo/dashboard.py --once            one frame, then exits

It only reads the hub (kubectl, HUB_CONTEXT or the current context): EdgeNodes, the
Rollout, the operator's Events and the hub NATS's /leafz for each leaf link's round trip.
The narration line is derived from that state, never scripted: what it says is what the
hub reports. Standard library only.
"""

from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import re
import subprocess
import sys
import textwrap
import time

ROLLOUT = "payload"
NATS_LEAFZ = "/api/v1/namespaces/nats/pods/nats-0:8222/proxy/leafz"
# The operator's Events worth narrating (operator/internal/controller, internal/ingest).
EVENT_REASONS = {
    "WaveStarted", "WavePromoted", "Succeeded", "Halted", "Paused",
    "RolledBack", "ContactLost", "ContactRestored",
}
WIDTH = 84
# Lines given to the narration (headline and detail, wrapped): a fixed height keeps the
# rollout, the table and the events in place from one frame to the next.
NARRATION_LINES = 4

CLOUDS = {"gcp": "GCP", "scaleway": "Scaleway"}


def rgb(r: int, g: int, b: int) -> str:
    return f"\033[38;2;{r};{g};{b}m"


RESET, BOLD, DIM = "\033[0m", "\033[1m", "\033[2m"
# Catppuccin Mocha, the ttyd theme of the recording.
GREEN, YELLOW, RED, BLUE = rgb(166, 227, 161), rgb(249, 226, 175), rgb(243, 139, 168), rgb(137, 180, 250)
MAUVE, TEAL, GREY, TEXT = rgb(203, 166, 247), rgb(148, 226, 213), rgb(108, 112, 134), rgb(205, 214, 244)
CLOUD_COLORS = {"gcp": BLUE, "scaleway": MAUVE}

ANSI = re.compile(r"\033\[[0-9;]*m")


def visible_len(s: str) -> int:
    return len(ANSI.sub("", s))


def pad(s: str, width: int) -> str:
    return s + " " * max(0, width - visible_len(s))


def cloud_of(node: dict) -> str:
    return node.get("metadata", {}).get("labels", {}).get("orbit.io/provider", "")


def cloud_label(provider: str) -> str:
    return CLOUDS.get(provider, provider or "—")


def touched(node: dict, rollout: dict | None) -> bool:
    """Whether this rollout run dispatched its target to the node (same rolloutId)."""
    rid = (rollout or {}).get("status", {}).get("rolloutId")
    return bool(rid) and node.get("status", {}).get("rolloutId") == rid


def clouds_phrase(nodes: list[dict]) -> str:
    names = sorted({cloud_label(cloud_of(n)) for n in nodes if cloud_of(n)})
    return " and ".join(names) if names else "the fleet"


def node_names(nodes: list[dict]) -> str:
    return ", ".join(
        f"{n['metadata']['name']} ({cloud_label(cloud_of(n))})" if cloud_of(n) else n["metadata"]["name"]
        for n in sorted(nodes, key=lambda n: n["metadata"]["name"])
    )


def narrate(target: str, rollout: dict | None, nodes: list[dict],
            now: dt.datetime | None = None) -> tuple[str, str]:
    """The headline and its detail line, from the hub's state only."""
    now = now or dt.datetime.now(dt.timezone.utc)
    spec = (rollout or {}).get("spec", {})
    status = (rollout or {}).get("status", {})
    if not rollout or spec.get("targetVersion") != target:
        return (f"Release {target} is a pull request: waiting for it to be merged…",
                "Merging it is the only action. Nobody logs in to a satellite: each agent pulls its "
                "desired state from the hub over NATS.")
    if status.get("targetVersion") != target or not status.get("phase"):
        return (f"Pull request merged: Flux applied release {target} to the hub.",
                "The operator plans the waves: a canary first, the rest of the fleet after.")
    fleet = spec.get("fleetRef", "the fleet")
    phase = status["phase"]
    run = [n for n in nodes if touched(n, rollout)]
    waves = len(spec.get("waves", [])) or 1
    wave = int(status.get("currentWave", 0))
    if phase == "Succeeded":
        return (f"✔ {target} runs on {len(run)} satellites across {clouds_phrase(run)}, from one pull request.",
                "Nobody logged in to a satellite: the agents pulled it, the hub only watched.")
    if phase == "Halted":
        who, spared = _halted(rollout, nodes)
        return (f"✖ {who} rejected {target} and rolled back by itself: the rollout halted.",
                f"The {spared} other satellite{'s' if spared != 1 else ''} of {fleet} never received it.")
    if phase == "Paused":
        return (f"Rollout paused at wave {wave + 1}/{waves} (spec.paused): nothing moves until Git says so.", "")
    if phase == "Progressing" and status.get("soakUntil"):
        # The wave passed its gate; the operator waits pauseFor before the next one.
        left = (dt.datetime.fromisoformat(status["soakUntil"].replace("Z", "+00:00")) - now).total_seconds()
        nxt = "the rest of the fleet" if wave + 2 >= waves else f"wave {wave + 2}"
        wait = f"{left:.0f} s " if left >= 1 else ""
        who = "the canary" if wave == 0 else f"wave {wave + 1}"
        return (f"Wave {wave + 1}/{waves} passed the health gate: watching {who} {wait}before {nxt}",
                f"If a satellite of {fleet} fails now, the rollout halts before going further.")
    if phase == "Progressing" and wave == 0:
        return (f"Wave 1/{waves} · canary first: {node_names(run) or '…'} → {target}",
                "Its agent verifies the new version and rolls back by itself if it stays unhealthy.")
    if phase == "Progressing":
        return (f"Wave {wave + 1}/{waves} · the canary passed the health gate: {target} to the rest of {fleet}",
                f"Across {clouds_phrase(nodes_in_fleet(nodes, rollout))}, at the same time.")
    return (f"Rollout {phase}: {target} to {fleet}.", "")


# --- The GIF's texts: record.py stores them, compose-gif.sh draws them in large type ---------

NUMBERS = {2: "two", 3: "three"}


def _clouds(nodes: list[dict], prefix: str) -> str:
    """ ", on GCP and Scaleway", or nothing when the satellites have no cloud label."""
    phrase = clouds_phrase(nodes)
    return f"{prefix}{phrase}" if phrase != "the fleet" else ""


def _halted(rollout: dict, nodes: list[dict]) -> tuple[str, int]:
    """Who rolled back, and how many satellites of the fleet the run never reached."""
    run = [n for n in nodes if touched(n, rollout)]
    rolled = [n for n in run if n.get("status", {}).get("phase") == "rolled-back"]
    spared = max(0, int(rollout.get("status", {}).get("nodes", 0)) - len(run))
    return (node_names(rolled) if rolled else "the canary"), spared


def caption(target: str, rollout: dict | None, nodes: list[dict]) -> str:
    """The GIF's subtitle at a key moment: what just happened, in a few words."""
    spec = (rollout or {}).get("spec", {})
    status = (rollout or {}).get("status", {})
    if not rollout or spec.get("targetVersion") != target:
        return f"A pull request releases {target}: waiting for its merge"
    if status.get("targetVersion") != target or not status.get("phase"):
        return f"Pull request merged: Flux applies {target} to the hub"
    phase = status["phase"]
    run = [n for n in nodes if touched(n, rollout)]
    wave = int(status.get("currentWave", 0))
    if phase == "Succeeded":
        return f"✔ {target} on {len(run)} satellites across {clouds_phrase(run)}"
    if phase == "Halted":
        return f"✖ {_halted(rollout, nodes)[0]} rolled back {target} by itself: halted"
    if phase == "Paused":
        return f"Rollout paused at wave {wave + 1}: nothing moves until Git says so"
    if wave == 0:
        return f"Canary first: {node_names(run) or 'one satellite'} gets {target}"
    return f"Canary healthy: {target} to the rest of the fleet{_clouds(nodes_in_fleet(nodes, rollout), ', on ')}"


def settle_caption(moment: dict, target: str, rollout: dict, nodes: list[dict]) -> None:
    """Rewords a key moment's caption from the hub's state, until the next moment. The
    canary's caption freezes once it names the canary: the next wave's nodes may adopt the
    run before a poll sees the rollout's new wave, and must not join it. The release moment
    is worded once, when noted."""
    if moment.get("what") == "release applied" or moment.get("named"):
        return
    moment["caption"] = caption(target, rollout, nodes)
    status = rollout.get("status", {})
    canary = status.get("phase") == "Progressing" and int(status.get("currentWave", 0)) == 0
    moment["named"] = canary and any(touched(n, rollout) for n in nodes)


def opening(target: str, phase: str, nodes: list[dict]) -> tuple[str, str]:
    """The GIF's opening message: what is about to happen, before it happens."""
    clouds = len({cloud_of(n) for n in nodes if cloud_of(n)})
    if phase == "Halted":
        return (f"Release {target} is broken",
                "The canary rejects it and rolls back by itself: the rest of the fleet never gets it.")
    many = f", {NUMBERS.get(clouds, clouds)} clouds" if clouds > 1 else ""
    return (f"Release {target}: one pull request{many}",
            f"A canary first, then the rest of the fleet{_clouds(nodes, ', on ')}.")


def verdict(target: str, rollout: dict | None, nodes: list[dict]) -> tuple[str, str]:
    """The GIF's closing card: the outcome, as the hub saw it."""
    status = (rollout or {}).get("status", {})
    if status.get("targetVersion") != target:
        return "", ""
    if status.get("phase") == "Halted":
        who, spared = _halted(rollout, nodes)
        return (f"✖ {target} stopped at the canary",
                f"{who} rolled back by itself · the {spared} other satellite{'s' if spared != 1 else ''} never got it")
    if status.get("phase") == "Succeeded":
        run = [n for n in nodes if touched(n, rollout)]
        return (f"✔ {target} on {len(run)} satellites",
                f"{_clouds(run, '')}{' · ' if _clouds(run, '') else ''}one pull request · nobody logged in to a satellite")
    return "", ""


# The "Node updates by outcome" bar each outcome adds.
OUTCOME_RESULTS = {"Succeeded": "succeeded", "Halted": "rolled_back"}


def outcome_queries(target: str, phase: str) -> list[str]:
    """What the hub's Prometheus must return before the recording stops, for Grafana to show
    the outcome: the rollout's phase, and its bar. The bars plot increase() of a counter,
    which shows only once two scrapes (30 s apart) follow the change, after the phase."""
    queries = [f'orbit_rollout_info{{rollout="{ROLLOUT}",target="{target}",phase="{phase}"}}']
    if phase in OUTCOME_RESULTS:
        queries.append(f'sum(increase(orbit_node_updates_total{{result="{OUTCOME_RESULTS[phase]}"}}[2m])) > 0')
    return queries


def nodes_in_fleet(nodes: list[dict], rollout: dict | None) -> list[dict]:
    run = [n for n in nodes if touched(n, rollout)]
    return run or nodes


def phase_cell(node: dict, target: str) -> str:
    st = node.get("status", {})
    phase = st.get("phase") or "—"
    if phase == "verifying":
        return f"{YELLOW}◌ verifying{RESET}"
    if phase == "applying":
        return f"{TEAL}↻ applying{RESET}"
    if phase == "rolled-back":
        return f"{RED}↶ rolled back{RESET}"
    if phase == "idle" and st.get("currentVersion") == target:
        return f"{GREEN}✔ healthy{RESET}"
    return f"{TEXT}{phase}{RESET}"


def link_cell(node: dict, rtts: dict[str, str]) -> str:
    st = node.get("status", {})
    if st.get("reachability") != "Reachable":
        return f"{RED}○ out of range{RESET}"
    rtt = rtts.get(node["metadata"]["name"])
    return f"{GREEN}●{RESET} {format_rtt(rtt)}" if rtt else f"{GREEN}●{RESET} in range"


def format_rtt(rtt: str) -> str:
    """NATS's Go duration (626µs, 1.057888ms, 2.1s) as milliseconds, one decimal."""
    m = re.fullmatch(r"([\d.]+)(ns|µs|us|ms|s)", rtt or "")
    if not m:
        return rtt
    ms = float(m.group(1)) * {"ns": 1e-6, "µs": 1e-3, "us": 1e-3, "ms": 1.0, "s": 1e3}[m.group(2)]
    return f"{ms:.1f} ms"


def rollout_line(target: str, rollout: dict | None) -> str:
    if not rollout:
        return f"{BOLD}ROLLOUT{RESET} {GREY}none yet{RESET}"
    spec, st = rollout.get("spec", {}), rollout.get("status", {})
    waves = len(spec.get("waves", [])) or 1
    wave = int(st.get("currentWave", 0))
    phase = st.get("phase", "Pending") if st.get("targetVersion") == spec.get("targetVersion") else "Pending"
    color = {"Succeeded": GREEN, "Halted": RED, "Progressing": YELLOW}.get(phase, TEXT)
    done = waves if phase == "Succeeded" else wave
    dots = "".join(f"{GREEN}●{RESET}" if i < done else (f"{YELLOW}●{RESET}" if i == wave else f"{GREY}○{RESET}")
                   for i in range(waves))
    return (f"{BOLD}ROLLOUT{RESET} {spec.get('fleetRef', '?')} → {BOLD}{spec.get('targetVersion', '?')}{RESET}   "
            f"{color}{phase}{RESET}   wave {dots}   "
            f"{GREEN}✔ {st.get('updated', 0)}{RESET}  {RED}✖ {st.get('failed', 0)}{RESET}  "
            f"{GREY}… {st.get('pending', 0)}{RESET}")


# An Event's note starts at column 29: " ▶ HH:MM:SS  Reason          ".
EVENT_NOTE_WIDTH = WIDTH - 29


def event_rows(events: list[dict], limit: int = 7) -> list[str]:
    """The operator's Events, oldest first. The newest is marked and bright, to be read; the
    satellite is named only on a node's Event (a rollout's are about the rollout shown)."""
    rows = []
    shown = events[-limit:]
    for i, e in enumerate(shown):
        newest = i == len(shown) - 1
        color = RED if e["type"] == "Warning" else TEAL
        when = e["time"].astimezone().strftime("%H:%M:%S")
        note = f"{e['object']}: {e['note']}" if e.get("kind") == "EdgeNode" else e["note"]
        # Two lines under the note's column, then cut: long enough for the agent's reason.
        parts = textwrap.wrap(note, EVENT_NOTE_WIDTH) or [""]
        if len(parts) > 2:
            parts = [parts[0], parts[1][: EVENT_NOTE_WIDTH - 1] + "…"]
        mark, text = (f"{YELLOW}▶{RESET}", f"{BOLD}{TEXT}") if newest else (" ", GREY)
        rows.append(f" {mark} {GREY}{when}{RESET}  {color}{BOLD if newest else ''}{e['reason']:<15}{RESET} "
                    f"{text}{parts[0]}{RESET}")
        rows += [" " * (WIDTH - EVENT_NOTE_WIDTH) + f"{text}{p}{RESET}" for p in parts[1:]]
    return rows


def render(target: str, state: dict) -> str:
    nodes = sorted(state["nodes"], key=lambda n: n["metadata"]["name"])
    rollout = state.get("rollout")
    headline, detail = narrate(target, rollout, nodes, state.get("now"))
    title = f" {BOLD}ORBIT{RESET}{GREY} · GitOps fleet management · one fleet, two clouds{RESET}"
    out = [title, f"{GREY}{'─' * WIDTH}{RESET}"]
    # The narration wraps under its marker rather than overflowing the recording, in a block
    # of fixed height.
    lines = [f" {BOLD}{YELLOW}▶{RESET} {BOLD}{line}{RESET}" if i == 0 else f"   {BOLD}{line}{RESET}"
             for i, line in enumerate(textwrap.wrap(headline, WIDTH - 3))]
    lines += [f"   {GREY}{line}{RESET}" for line in textwrap.wrap(detail, WIDTH - 3)]
    out += (lines + [""] * NARRATION_LINES)[:NARRATION_LINES]
    out += ["", " " + rollout_line(target, rollout), ""]

    cols = [(" SATELLITE", 11), ("CLOUD", 11), ("CONSTELLATION", 15), ("VERSION", 9), ("STATE", 15), ("LINK", 12)]
    out.append(f"{GREY}" + "".join(pad(h, w) for h, w in cols) + f"{RESET}")
    for n in nodes:
        st = n.get("status", {})
        provider = cloud_of(n)
        version = st.get("currentVersion", "—")
        vcolor = GREEN + BOLD if version == target else TEXT
        in_run = touched(n, rollout)
        name = f"{BOLD}{n['metadata']['name']}{RESET}" if in_run else n["metadata"]["name"]
        cells = [
            " " + name,
            f"{CLOUD_COLORS.get(provider, TEXT)}☁ {cloud_label(provider)}{RESET}",
            n["metadata"].get("labels", {}).get("orbit.io/constellation", "—"),
            f"{vcolor}{version}{RESET}",
            phase_cell(n, target),
            link_cell(n, state.get("rtts", {})),
        ]
        out.append("".join(pad(c, w) for c, (_, w) in zip(cells, cols)))

    out += ["", f" {BOLD}EVENTS{RESET} {GREY}(reported by the operator){RESET}"]
    rows = event_rows(state.get("events", []))
    out += rows or [f" {GREY}—{RESET}"]
    return "\n".join(out)


# --- Reading the hub (kubectl) -------------------------------------------------------------


def kubectl(ctx: str, *args: str) -> str:
    res = subprocess.run(["kubectl", "--context", ctx, *args], capture_output=True, text=True, timeout=15)
    if res.returncode != 0:
        raise RuntimeError(f"kubectl {' '.join(args)}: {res.stderr.strip()}")
    return res.stdout


def event_time(e: dict) -> dt.datetime | None:
    """When the Event last happened: a series' last occurrence, else its own time."""
    for v in ((e.get("series") or {}).get("lastObservedTime"), e.get("eventTime"),
              e.get("deprecatedLastTimestamp"), e.get("metadata", {}).get("creationTimestamp")):
        if v:
            return dt.datetime.fromisoformat(v.replace("Z", "+00:00"))
    return None


def parse_events(raw: dict, since: dt.datetime) -> list[dict]:
    """The operator's narrated Events (events.k8s.io/v1) since `since`, oldest first."""
    out = []
    for e in raw.get("items", []):
        when = event_time(e)
        if e.get("reason") not in EVENT_REASONS or not when or when < since:
            continue
        reg = e.get("regarding", {})
        out.append({"time": when, "type": e.get("type", "Normal"), "reason": e["reason"],
                    "kind": reg.get("kind", ""), "object": reg.get("name", "?"),
                    "note": (e.get("note") or "").strip()})
    return sorted(out, key=lambda e: e["time"])


def parse_rtts(leafz: dict) -> dict[str, str]:
    """Leaf round trips by satellite: the leaf server is <sat>-nats-leaf-0 (gitops/platform/nats-leaf)."""
    return {re.sub(r"-nats-leaf-0$", "", leaf.get("name", "")): leaf.get("rtt", "")
            for leaf in leafz.get("leafs", []) if leaf.get("name")}


def fetch(ctx: str, since: dt.datetime) -> dict:
    nodes = json.loads(kubectl(ctx, "get", "edgenodes", "-o", "json"))["items"]
    try:
        rollout = json.loads(kubectl(ctx, "get", "rollout", ROLLOUT, "-o", "json"))
    except RuntimeError:
        rollout = None
    events = parse_events(json.loads(kubectl(ctx, "get", "events.events.k8s.io", "-A", "-o", "json")), since)
    try:
        rtts = parse_rtts(json.loads(kubectl(ctx, "get", "--raw", NATS_LEAFZ)))
    except (RuntimeError, json.JSONDecodeError):
        rtts = {}
    return {"nodes": nodes, "rollout": rollout, "events": events, "rtts": rtts}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    mode = ap.add_mutually_exclusive_group(required=True)
    mode.add_argument("--watch", metavar="VERSION", help="redraw every 2 s, narrating the rollout to VERSION")
    mode.add_argument("--once", action="store_true", help="one frame of the current rollout, then exit")
    ap.add_argument("--events-since", type=int, default=30, metavar="SECONDS",
                    help="show the operator's Events from this long before the start (default 30)")
    args = ap.parse_args()

    ctx = os.environ.get("HUB_CONTEXT") or kubectl_current_context()
    since = dt.datetime.now(dt.timezone.utc) - dt.timedelta(seconds=args.events_since)
    if args.once:
        state = fetch(ctx, since)
        target = (state["rollout"] or {}).get("spec", {}).get("targetVersion", "?")
        print(render(target, state))
        return 0
    sys.stdout.write("\033[?25l")  # hide the cursor
    try:
        while True:
            try:
                frame = render(args.watch, fetch(ctx, since))
            except (RuntimeError, subprocess.TimeoutExpired) as err:
                frame = f"{RED}hub unreachable: {err}{RESET}"
            # Home + clear below each line: no flicker, nothing left from a longer frame.
            sys.stdout.write("\033[H" + "\n".join(line + "\033[K" for line in frame.split("\n")) + "\033[J")
            sys.stdout.flush()
            time.sleep(2)
    except KeyboardInterrupt:
        return 0
    finally:
        sys.stdout.write("\033[?25h" + RESET + "\n")


def kubectl_current_context() -> str:
    return subprocess.run(["kubectl", "config", "current-context"], capture_output=True, text=True,
                          check=True).stdout.strip()


if __name__ == "__main__":
    sys.exit(main())
