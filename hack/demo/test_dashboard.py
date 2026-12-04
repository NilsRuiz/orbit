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
    def test_waits_for_flux_until_git_names_the_target(self):
        head, _ = d.narrate("1.4.0", rollout(target="1.3.0", phase="Succeeded"), [])
        self.assertIn("waiting for Flux to apply 1.4.0", head)
        head, _ = d.narrate("1.4.0", None, [])
        self.assertIn("waiting for Flux", head)

    def test_operator_not_started_yet(self):
        head, _ = d.narrate("1.4.0", rollout(status_target="1.3.0", phase="Succeeded"), [])
        self.assertIn("starts rolling out 1.4.0", head)

    def test_canary_names_its_satellites_and_cloud(self):
        nodes = [node("sat-4", "scaleway", rid=RID, phase="verifying"), node("sat-1", "gcp")]
        head, detail = d.narrate("1.4.0", rollout(wave=0), nodes)
        self.assertEqual(head, "Wave 1/2 · canary first: sat-4 (Scaleway) → 1.4.0")
        self.assertIn("rolls back by itself", detail)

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
        events = [{"time": t, "type": "Warning", "reason": "RolledBack", "object": "sat-4", "note": "x" * 200}]
        out = plain(d.render("6.6.6", {"nodes": [], "rollout": None, "rtts": {}, "events": events}))
        row = next(line for line in out.splitlines() if "RolledBack" in line)
        self.assertTrue(row.endswith("…"))
        self.assertLessEqual(len(row), d.WIDTH)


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
            {"reason": "RolledBack", "type": "Warning", "regarding": {"name": "sat-4"}, "note": "c",
             "series": {"lastObservedTime": "2026-12-04T18:43:00Z"}, "eventTime": "2026-12-04T18:30:00Z"},
        ]}
        got = d.parse_events(raw, since)
        self.assertEqual([(e["reason"], e["object"]) for e in got],
                         [("WaveStarted", "payload"), ("WavePromoted", "payload"), ("RolledBack", "sat-4")])


if __name__ == "__main__":
    unittest.main()
