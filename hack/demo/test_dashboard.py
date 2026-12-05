"""Tests of the demo's terminal view: python3 -m unittest discover -s hack/demo"""

import datetime as dt
import unittest

import dashboard as d

RID = "payload-7"


def node(name, provider="", constellation="", version="1.3.0", phase="idle", rid="", reach="Reachable"):
    labels = {k: v for k, v in (("orbit.io/provider", provider), ("orbit.io/constellation", constellation)) if v}
    return {"metadata": {"name": name, "labels": labels},
            "status": {"currentVersion": version, "phase": phase, "rolloutId": rid, "reachability": reach}}


def rollout(target="1.4.0", phase="Progressing", wave=0, status_target=None, nodes=4, waves=2, **counts):
    return {"spec": {"fleetRef": "cross-cloud", "targetVersion": target, "waves": [{}] * waves},
            "status": {"rolloutId": RID, "targetVersion": status_target or target, "phase": phase,
                       "currentWave": wave, "nodes": nodes, **counts}}


def plain(s):
    return d.ANSI.sub("", s)


class Narrate(unittest.TestCase):
    def test_waits_for_the_pull_request_until_git_names_the_target(self):
        head, _ = d.narrate("1.4.0", rollout(target="1.3.0", phase="Succeeded"), [])
        self.assertEqual(head, "Release 1.4.0 is a pull request: waiting for it to be merged…")
        head, _ = d.narrate("1.4.0", None, [])
        self.assertIn("waiting for it to be merged", head)

    def test_the_merged_pull_request_triggers_the_release(self):
        head, _ = d.narrate("1.4.0", rollout(status_target="1.3.0", phase="Succeeded"), [])
        self.assertEqual(head, "Pull request merged: Flux applied release 1.4.0 to the hub.")

    def test_canary_names_its_satellites_and_cloud(self):
        nodes = [node("sat-4", "scaleway", rid=RID, phase="verifying"), node("sat-1", "gcp")]
        head, detail = d.narrate("1.4.0", rollout(wave=0), nodes)
        self.assertEqual(head, "Wave 1/2 · canary first: sat-4 (Scaleway) → 1.4.0")
        self.assertIn("rolls back by itself", detail)

    def test_soak_after_the_canary_passed(self):
        nodes = [node("sat-4", "scaleway", version="1.4.0", rid=RID)]
        ro = rollout(wave=0)
        ro["status"]["soakUntil"] = "2026-12-04T18:42:33Z"
        now = d.dt.datetime(2026, 12, 4, 18, 42, 13, tzinfo=d.dt.timezone.utc)
        head, detail = d.narrate("1.4.0", ro, nodes, now)
        self.assertEqual(head, "Wave 1/2 passed the health gate: watching the canary 20 s before the rest of the fleet")
        self.assertIn("cross-cloud", detail)
        # Once the soak is over and the next wave not started yet, no countdown below zero.
        head, _ = d.narrate("1.4.0", ro, nodes, now + d.dt.timedelta(seconds=30))
        self.assertIn("before the rest of the fleet", head)
        self.assertNotIn("-", head.split("canary")[1])

    def test_second_wave_spans_both_clouds(self):
        nodes = [node("sat-4", "scaleway", rid=RID), node("sat-1", "gcp", rid=RID)]
        head, detail = d.narrate("1.4.0", rollout(wave=1), nodes)
        self.assertIn("Wave 2/2", head)
        self.assertEqual(detail, "Across GCP and Scaleway, at the same time.")

    def test_succeeded_counts_the_run_only(self):
        nodes = [node("sat-1", "gcp", version="1.4.0", rid=RID), node("sat-4", "scaleway", version="1.4.0", rid=RID),
                 node("sat-3", "gcp", version="1.0.0")]
        head, _ = d.narrate("1.4.0", rollout(phase="Succeeded", wave=1), nodes)
        self.assertEqual(head, "✔ 1.4.0 runs on 2 satellites across GCP and Scaleway, from one pull request.")

    def test_halted_names_the_canary_that_rolled_back_and_the_spared(self):
        nodes = [node("sat-4", "scaleway", version="1.4.0", phase="rolled-back", rid=RID),
                 node("sat-1", "gcp", version="1.4.0"), node("sat-2", "gcp", version="1.4.0")]
        head, detail = d.narrate("6.6.6", rollout(target="6.6.6", phase="Halted", nodes=4), nodes)
        self.assertEqual(head, "✖ sat-4 (Scaleway) rejected 6.6.6 and rolled back by itself: the rollout halted.")
        self.assertEqual(detail, "The 3 other satellites of cross-cloud never received it.")

    def test_no_provider_label_still_narrates(self):
        head, _ = d.narrate("1.2.0", rollout(target="1.2.0"), [node("sat-1", rid=RID)])
        self.assertEqual(head, "Wave 1/2 · canary first: sat-1 → 1.2.0")


class GifTexts(unittest.TestCase):
    """The GIF's opening message, subtitles and verdict: short, readable when scaled down."""

    def cross_cloud(self, phase="Succeeded"):
        return [node("sat-1", "gcp", version="1.4.0", rid=RID), node("sat-4", "scaleway", version="1.4.0", rid=RID),
                node("sat-9", "scaleway", constellation="beta")]

    def test_captions_follow_the_release(self):
        nodes = self.cross_cloud()
        cases = [
            (rollout(status_target="1.3.0", phase="Succeeded"), "Pull request merged: Flux applies 1.4.0 to the hub"),
            (rollout(wave=0), "Canary first: sat-1 (GCP), sat-4 (Scaleway) gets 1.4.0"),
            (rollout(wave=1), "Canary healthy: 1.4.0 to the rest of the fleet, on GCP and Scaleway"),
            (rollout(phase="Succeeded", wave=1), "✔ 1.4.0 on 2 satellites across GCP and Scaleway"),
        ]
        for ro, want in cases:
            with self.subTest(want=want):
                self.assertEqual(d.caption("1.4.0", ro, nodes), want)

    def test_caption_of_a_halt_names_who_rolled_back(self):
        nodes = [node("sat-4", "scaleway", version="1.3.0", phase="rolled-back", rid=RID)]
        self.assertEqual(d.caption("6.6.6", rollout(target="6.6.6", phase="Halted"), nodes),
                         "✖ sat-4 (Scaleway) rolled back 6.6.6 by itself: halted")

    def test_captions_without_clouds_do_not_name_any(self):
        nodes = [node("sat-1", version="1.4.0", rid=RID)]
        self.assertEqual(d.caption("1.4.0", rollout(wave=1), nodes), "Canary healthy: 1.4.0 to the rest of the fleet")

    def test_opening_says_what_is_about_to_happen(self):
        head, sub = d.opening("1.4.0", "Succeeded", self.cross_cloud())
        self.assertEqual(head, "Release 1.4.0: one pull request, two clouds")
        self.assertIn("canary first", sub.lower())
        head, sub = d.opening("6.6.6", "Halted", self.cross_cloud())
        self.assertEqual(head, "Release 6.6.6 is broken")
        self.assertIn("never gets it", sub)

    def test_verdict_sums_up_the_outcome(self):
        big, sub = d.verdict("1.4.0", rollout(phase="Succeeded", wave=1), self.cross_cloud())
        self.assertEqual(big, "✔ 1.4.0 on 2 satellites")
        self.assertIn("GCP and Scaleway", sub)
        nodes = [node("sat-4", "scaleway", phase="rolled-back", rid=RID)]
        big, sub = d.verdict("6.6.6", rollout(target="6.6.6", phase="Halted", nodes=5), nodes)
        self.assertEqual(big, "✖ 6.6.6 stopped at the canary")
        self.assertIn("the 4 other satellites never got it", sub)

    def test_a_caption_freezes_once_it_names_the_canary(self):
        moment = {"what": "Progressing, wave index 0"}
        # Dispatched, not yet acknowledged: no name yet, the caption keeps following the hub.
        d.settle_caption(moment, "1.4.0", rollout(wave=0), [node("sat-5", "scaleway")])
        self.assertEqual(moment["caption"], "Canary first: one satellite gets 1.4.0")
        d.settle_caption(moment, "1.4.0", rollout(wave=0), [node("sat-5", "scaleway", rid=RID)])
        self.assertEqual(moment["caption"], "Canary first: sat-5 (Scaleway) gets 1.4.0")
        # The next wave's nodes adopt the run before the poll sees the rollout's new wave:
        # the canary's caption must not take them in.
        later = [node(n, c, rid=RID) for n, c in (("sat-1", "gcp"), ("sat-2", "gcp"), ("sat-5", "scaleway"))]
        d.settle_caption(moment, "1.4.0", rollout(wave=0), later)
        self.assertEqual(moment["caption"], "Canary first: sat-5 (Scaleway) gets 1.4.0")

    def test_later_waves_keep_following_the_hub(self):
        # Wave 2's clouds are those of the satellites it reached: they come over a few polls.
        moment = {"what": "Progressing, wave index 1"}
        d.settle_caption(moment, "1.4.0", rollout(wave=1), [node("sat-5", "scaleway", rid=RID), node("sat-1", "gcp")])
        self.assertEqual(moment["caption"], "Canary healthy: 1.4.0 to the rest of the fleet, on Scaleway")
        d.settle_caption(moment, "1.4.0", rollout(wave=1),
                         [node("sat-5", "scaleway", rid=RID), node("sat-1", "gcp", rid=RID)])
        self.assertEqual(moment["caption"], "Canary healthy: 1.4.0 to the rest of the fleet, on GCP and Scaleway")

    def test_the_release_moment_keeps_its_caption(self):
        moment = {"what": "release applied", "caption": "Pull request merged: Flux applies 1.4.0 to the hub"}
        d.settle_caption(moment, "1.4.0", rollout(wave=0), [node("sat-5", "scaleway", rid=RID)])
        self.assertEqual(moment["caption"], "Pull request merged: Flux applies 1.4.0 to the hub")

    def test_gif_texts_fit_their_band(self):
        # 1700 px wide at 36 px bold: about 75 characters.
        nodes = [node(f"sat-{i}", "scaleway", rid=RID, phase="rolled-back") for i in range(1, 3)]
        for ro in (rollout(wave=0), rollout(phase="Halted"), rollout(phase="Succeeded")):
            self.assertLessEqual(len(d.caption("1.4.0", ro, nodes)), 75)


class Outcome(unittest.TestCase):
    """What Prometheus must hold before the recording stops, for Grafana to show the outcome."""

    def test_a_halt_waits_for_the_rolled_back_bar(self):
        queries = d.outcome_queries("6.6.6", "Halted")
        self.assertIn('orbit_rollout_info{rollout="payload",target="6.6.6",phase="Halted"}', queries)
        # The bars plot increase() of a counter: it needs two scrapes after the rollback.
        self.assertIn('sum(increase(orbit_node_updates_total{result="rolled_back"}[2m])) > 0', queries)

    def test_a_success_waits_for_the_succeeded_bar(self):
        self.assertIn('sum(increase(orbit_node_updates_total{result="succeeded"}[2m])) > 0',
                      d.outcome_queries("1.4.0", "Succeeded"))

    def test_the_bars_query_is_the_dashboards(self):
        # Same counter and window as the "Node updates by outcome" panel.
        import json
        import pathlib
        board = pathlib.Path(__file__).parents[2] / "gitops/platform/monitoring/dashboards/demo.json"
        exprs = [t["expr"] for p in json.loads(board.read_text())["panels"] for t in p.get("targets", [])]
        self.assertIn("sum by (result) (increase(orbit_node_updates_total[2m]))", exprs)


class Render(unittest.TestCase):
    def test_rows_show_cloud_state_and_link(self):
        nodes = [node("sat-4", "scaleway", "gamma", version="1.4.0", phase="verifying", rid=RID),
                 node("sat-1", "gcp", "alpha", reach="Unreachable"), node("sat-3")]
        out = plain(d.render("1.4.0", {"nodes": nodes, "rollout": rollout(updated=1),
                                       "rtts": {"sat-4": "6.539315ms"}, "events": []}))
        lines = out.splitlines()
        sat4 = next(line for line in lines if line.startswith(" sat-4"))
        self.assertRegex(sat4, r"☁ Scaleway\s+gamma\s+1\.4\.0\s+◌ verifying\s+● 6\.5 ms")
        self.assertIn("○ out of range", next(line for line in lines if line.startswith(" sat-1")))
        self.assertIn("☁ —", next(line for line in lines if line.startswith(" sat-3")))
        self.assertTrue(all(len(line) <= d.WIDTH for line in lines), "a line overflows the recording")

    def test_every_narration_fits_the_recording(self):
        run = [node("sat-4", "scaleway", phase="rolled-back", rid=RID), node("sat-5", "scaleway", rid=RID),
               node("sat-1", "gcp", rid=RID)]
        for ro in (None, rollout(status_target="1.3.0"), rollout(wave=0), rollout(wave=1),
                   rollout(phase="Succeeded"), rollout(phase="Halted"), rollout(phase="Paused")):
            out = plain(d.render("1.4.0", {"nodes": run, "rollout": ro, "rtts": {}, "events": []}))
            too_long = [line for line in out.splitlines() if len(line) > d.WIDTH]
            self.assertEqual(too_long, [], (ro or {}).get("status"))

    def test_events_are_shown_newest_last_and_truncated(self):
        t = dt.datetime(2026, 12, 4, 18, 41, 2, tzinfo=dt.timezone.utc)
        events = [{"time": t, "type": "Warning", "reason": "RolledBack", "kind": "EdgeNode", "object": "sat-4",
                   "note": "x" * 200}]
        rows = [plain(r) for r in d.event_rows(events)]
        self.assertEqual(len(rows), 2, "a long note wraps on two lines, then is cut")
        self.assertIn("RolledBack", rows[0])
        self.assertTrue(rows[1].endswith("…"))
        self.assertEqual(len(rows[1]) - len(rows[1].lstrip()), rows[0].index("sat-4:"), "aligned under the note")
        self.assertTrue(all(len(r) <= d.WIDTH for r in rows))

    def test_newest_event_is_marked_and_only_node_events_name_their_object(self):
        t = dt.datetime(2026, 12, 4, 18, 41, 2, tzinfo=dt.timezone.utc)
        events = [
            {"time": t, "type": "Normal", "reason": "WaveStarted", "kind": "Rollout", "object": "payload",
             "note": "Wave 1 of 2 started: 1 nodes to 6.6.6"},
            {"time": t + dt.timedelta(seconds=90), "type": "Warning", "reason": "RolledBack", "kind": "EdgeNode",
             "object": "sat-4", "note": "Rolled back to 1.4.0"},
        ]
        rows = [plain(r) for r in d.event_rows(events)]
        self.assertNotIn("▶", rows[0])
        self.assertNotIn("payload", rows[0])
        self.assertIn("Wave 1 of 2 started", rows[0])
        self.assertIn("▶", rows[1])
        self.assertIn("sat-4: Rolled back to 1.4.0", rows[1])

    def test_narration_block_has_a_fixed_height(self):
        """The table and the events stay in place whatever the narration says."""
        nodes = [node("sat-1", "gcp", rid=RID)]
        rows = []
        for ro in (None, rollout(wave=0), rollout(phase="Succeeded")):
            out = plain(d.render("1.4.0", {"nodes": nodes, "rollout": ro, "rtts": {}, "events": []}))
            rows.append(next(i for i, line in enumerate(out.splitlines()) if line.startswith(" ROLLOUT")))
        self.assertEqual(len(set(rows)), 1, rows)


class Parse(unittest.TestCase):
    def test_rtt_formats(self):
        self.assertEqual(d.format_rtt("626µs"), "0.6 ms")
        self.assertEqual(d.format_rtt("1.057888ms"), "1.1 ms")
        self.assertEqual(d.format_rtt("2.1s"), "2100.0 ms")
        self.assertEqual(d.format_rtt("odd"), "odd")

    def test_leaf_names_map_to_satellites(self):
        leafz = {"leafs": [{"name": "sat-4-nats-leaf-0", "rtt": "6ms"}, {"rtt": "1ms"}]}
        self.assertEqual(d.parse_rtts(leafz), {"sat-4": "6ms"})

    def test_events_filtered_by_reason_and_time_sorted(self):
        since = dt.datetime(2026, 12, 4, 18, 0, tzinfo=dt.timezone.utc)
        raw = {"items": [
            {"reason": "WavePromoted", "type": "Normal", "regarding": {"name": "payload"}, "note": "b",
             "eventTime": "2026-12-04T18:42:13.000000Z"},
            {"reason": "WaveStarted", "type": "Normal", "regarding": {"name": "payload"}, "note": "a",
             "eventTime": "2026-12-04T18:41:02.123456Z"},
            {"reason": "WaveStarted", "regarding": {"name": "old"}, "eventTime": "2026-12-04T17:00:00Z"},
            {"reason": "Pulled", "regarding": {"name": "pod"}, "eventTime": "2026-12-04T18:41:00Z"},
            {"reason": "RolledBack", "type": "Warning", "regarding": {"kind": "EdgeNode", "name": "sat-4"}, "note": "c",
             "series": {"lastObservedTime": "2026-12-04T18:43:00Z"}, "eventTime": "2026-12-04T18:30:00Z"},
        ]}
        got = d.parse_events(raw, since)
        self.assertEqual([(e["reason"], e["object"]) for e in got],
                         [("WaveStarted", "payload"), ("WavePromoted", "payload"), ("RolledBack", "sat-4")])
        self.assertEqual(got[2]["kind"], "EdgeNode")


if __name__ == "__main__":
    unittest.main()
