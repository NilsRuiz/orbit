# VHS tape (https://github.com/charmbracelet/vhs v0.12.1) of the README's second demo GIF: a
# bad version stopped at its canary, whichever cloud it runs on. Recorded during a
# multi-cloud session (docs/runbooks/cloud-demo.md), after cross-cloud.tape, from the
# repository's root:
#
#   HUB_CONTEXT=gke_<PROJECT_ID>_europe-west1-b_orbit-hub-dev vhs docs/demo/canary.tape
#
# then merge the pull request releasing 6.6.6 (never healthy) to the cross-cloud Fleet while
# it waits. The waits for Flux are hidden; the GIF plays 4× faster than real time.

Output docs/images/demo/canary.gif

Require kubectl
Require jq

Set Shell bash
Set FontSize 15
Set Width 1180
Set Height 620
Set Padding 20
Set Theme "Catppuccin Mocha"
Set TypingSpeed 120ms
Set PlaybackSpeed 4

Hide
Type "PS1='$ ' && clear"
Enter
Show

Type "# A bad release: 6.6.6 never becomes healthy"
Enter
Type "hack/demo/show.sh watch 6.6.6"
Enter
Hide
Wait+Screen@10m /Rollout cross-cloud/
Show
Wait+Screen@8m /Halted/
Sleep 12s

Type "# The canary rolled back by itself; no other satellite got 6.6.6"
Enter
Sleep 12s
