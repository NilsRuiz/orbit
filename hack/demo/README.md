# Demo

Two things live here:

- **The local demo manifests** (`fleet.yaml`, `rollout.yaml`): `make demo-apply`,
  `make demo-release VERSION=…`, used by the compose fleet and the k3d fleet.
- **The tooling of the README's demo GIFs**: a rollout filmed live, the terminal view next to
  Grafana. The GIFs are recorded on the multi-cloud fleet (GKE + Scaleway,
  `docs/runbooks/cloud-demo.md`); the k3d fleet is only for rehearsals.

## How a GIF is made

| Step | Tool | What it does |
|---|---|---|
| Terminal view | `dashboard.py` | Redraws the hub's state every 2 s: narration, rollout, satellites (cloud, version, state, leaf round trip), the operator's Events. Read-only. |
| Grafana | `Orbit / Demo` dashboard | Five large panels on the same metrics as Fleet and Rollouts, sized for half a GIF. |
| Filming | `record.py` | One headless Chromium (Playwright) films both in real time, on one clock: `dashboard.py` served by `ttyd`, Grafana in kiosk mode through a port-forward. |
| Texts | `dashboard.py` | What the GIF says in large type, worded from the hub's state: the opening message (what is about to happen), a subtitle per key moment, the closing verdict. `record.py` stores them in `meta.json`. |
| Assembly | `compose-gif.sh` | The opening message (3 s) and two fields zoomed in (4 s each: each satellite's cloud and version, then Grafana's versions per cloud), then both halves side by side, each under its title, sped up (`SPEED`, default 4×), held at each key moment (`PAUSE`, 2.5 s) under its subtitle, then the last frame held (2.5 s: Grafana's outcome bar comes last) and the verdict (3 s). `INTRO=0` and `END=0` drop the cards; `HEADLINE`, `SUBLINE`, `VERDICT`, `VERDICT_SUB` reword them. Every card is a still: one frame each. Refuses anything over GitHub's 10 MB. |

**Nothing is scripted or edited.** The narration is derived from the hub's state, not
typed; the release is a pull request merged during the recording; the only cut is the wait
for Flux before the rollout starts. Grafana's side lags the terminal by up to ~30 s (the
scrape interval): after the rollout ends, `record.py` keeps filming until the hub's
Prometheus has the outcome, plus one Grafana refresh, so the GIF ends with both sides agreeing.

Why not VHS: VHS writes a terminal session on its own clock (hidden waits, typed
commands), which cannot be synchronised with a browser recording of Grafana. Filming both
pages live in one browser keeps them on the same clock.

## Setup (once, on your machine)

```bash
sudo apt install ffmpeg ttyd gifsicle jq
python3 -m venv ~/.cache/orbit/demo-venv
~/.cache/orbit/demo-venv/bin/pip install -r hack/demo/requirements.txt
~/.cache/orbit/demo-venv/bin/playwright install chromium
```

Playwright (Microsoft, released monthly) is a dependency of `record.py` only, on your
machine: nothing in the fleet uses it.

## Rehearse on the k3d fleet

```bash
SOURCE=local make fleet-up                  # the working tree: the Orbit / Demo dashboard
make fleet-demo-apply
export HUB_CONTEXT=k3d-orbit-fleet-hub
hack/demo/dashboard.py --watch 1.2.0        # the terminal view alone, any time
GRAFANA_PASSWORD=$(kubectl --context $HUB_CONTEXT -n monitoring get secret kube-prometheus-stack-grafana \
  -o jsonpath='{.data.admin-password}' | base64 -d) \
  ~/.cache/orbit/demo-venv/bin/python hack/demo/record.py --version 1.2.0 --name rehearsal
make fleet-release VERSION=1.2.0            # second terminal, once record.py says "filming"
hack/demo/compose-gif.sh .cache/demo/rehearsal-<date> .cache/demo/rehearsal.gif
```

The k3d satellites have no `orbit.io/provider` label: their cloud shows as `—`.

## Record on the multi-cloud fleet

The fleet up (`docs/runbooks/cloud-demo.md`, multi-cloud), all five satellites Reachable,
the `cross-cloud` Fleet lined up on one version and the Rollout `Succeeded` (a release once
the Scaleway nodes have registered, #193): each GIF starts from a stable fleet. Then, for
each GIF, start `record.py`, and merge the release's pull request when it says "filming".
To film 6.6.6 again, the canary must first succeed an update: an agent does not retry the
last version that failed on it until one succeeds.

```bash
export HUB_CONTEXT=gke_<PROJECT_ID>_europe-west1-b_orbit-hub-dev
export GRAFANA_PASSWORD=…                   # docs/runbooks/cloud-demo.md, Monitoring
~/.cache/orbit/demo-venv/bin/python hack/demo/record.py --version 1.4.0 --name cross-cloud
# Five satellites changing: 6 fps keeps it under 10 MB.
FPS=6 hack/demo/compose-gif.sh .cache/demo/cross-cloud-<date> docs/images/demo/cross-cloud.gif

~/.cache/orbit/demo-venv/bin/python hack/demo/record.py --version 6.6.6 --name canary
# The canary's verification makes this one longer: 5× and 6 fps keep it under 10 MB.
SPEED=5 FPS=6 TITLE="Orbit · a bad version stopped at its canary, on GKE + Scaleway · recorded live, 5× speed" \
  hack/demo/compose-gif.sh .cache/demo/canary-<date> docs/images/demo/canary.gif
```

Over 10 MB, `compose-gif.sh` writes nothing and says which levers to pull (`FPS`,
`LOSSY`, `WIDTH`, `SPEED`).

## Tests

`make verify-demo` (in `make verify`): the terminal view's narration, rows and parsing,
on fixtures. `make test-demo` also assembles a GIF from a synthetic recording (ffmpeg,
gifsicle): sync, size, refusals. The hack workflow runs both.
