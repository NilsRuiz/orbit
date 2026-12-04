# VHS tape (https://github.com/charmbracelet/vhs v0.12.1) of the README's first demo GIF: one
# fleet on two clouds, and one release crossing them. Recorded during a multi-cloud session
# (docs/runbooks/cloud-demo.md), the fleet up and on 1.3.0, from the repository's root:
#
#   HUB_CONTEXT=gke_<PROJECT_ID>_europe-west1-b_orbit-hub-dev vhs docs/demo/cross-cloud.tape
#
# then merge the pull request releasing 1.4.0 to the cross-cloud Fleet while it waits. The
# waits for Flux are hidden; the GIF plays 3× faster than real time (its caption says so).

Output docs/images/demo/cross-cloud.gif

Require kubectl
Require jq

Set Shell bash
Set FontSize 15
Set Width 1180
Set Height 620
Set Padding 20
Set Theme "Catppuccin Mocha"
Set TypingSpeed 90ms
Set PlaybackSpeed 3

Hide
Type "PS1='$ ' && clear"
Enter
Show

Type "# Orbit: one fleet of satellites, on GCP and Scaleway"
Enter
Type "hack/demo/show.sh fleet"
Enter
Sleep 9s

Type "# Each satellite dials the hub (GKE) through a TLS leaf link"
Enter
Type "hack/demo/show.sh links"
Enter
Sleep 9s

Type "# A release is a pull request: 1.4.0 to the cross-cloud fleet, canary first"
Enter
Type "hack/demo/show.sh watch 1.4.0"
Enter
Hide
Wait+Screen@10m /Rollout cross-cloud/
Show
Wait+Screen@6m /Succeeded/
Sleep 9s
