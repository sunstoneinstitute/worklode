#!/usr/bin/env bash
# Tests agent_change in .github/workflows/pr-checks.yml: which pull requests and
# merge-queue builds are an unattended agent's, and so stay off hel01 (WL-1860).
#
# The function is read out of the workflow, so this tests what CI runs. `gh` is
# a stand-in that answers from $TITLES and $AUTHORS.
set -euo pipefail

WORKFLOW="$(dirname "$0")/../.github/workflows/pr-checks.yml"
body="$(sed -n '/^          agent_change() {$/,/^          }$/p' "$WORKFLOW")"
[ -n "$body" ] || { echo "FAIL: agent_change not found in $WORKFLOW"; exit 1; }
eval "$body"

gh() {
    case "$2" in
        */compare/*) [ "$TITLES" != FAIL ] || return 1; printf '%s' "$TITLES" ;;
        */pulls/*) sed -n "s/^${2##*/} //p" <<<"$AUTHORS" | grep . ;;
    esac
}

REPO=o/r MG_BASE_SHA=a MG_HEAD_SHA=b
AUTHORS='1 ann
2 runs[bot]
3 bob'
fails=0
check() { # want name event app author titles
    local want=$1 name=$2 got=no
    GITHUB_EVENT_NAME=$3 AGENT_APP=$4 AUTHOR=$5 TITLES=$6
    if agent_change; then got=yes; fi
    if [ "$got" != "$want" ]; then
        echo "FAIL: $name — want $want, got $got"
        fails=$((fails + 1))
    fi
}

check no  "no App configured"           pull_request ''          ann         ''
check no  "a person's pull request"     pull_request 'runs[bot]' ann         ''
check yes "the App's pull request"      pull_request 'runs[bot]' 'runs[bot]' ''
check no  "a look-alike login"          pull_request 'runs[bot]' 'runsb'     ''
check no  "queue without an App"        merge_group  ''          ''          'X (#2)'
check no  "queue of people's changes"   merge_group  'runs[bot]' ''          $'X (#1)\nY (#3)'
check yes "queue with one of the App's" merge_group  'runs[bot]' ''          $'X (#1)\nY (#2)\nZ (#3)'
check yes "queue that cannot be read"   merge_group  'runs[bot]' ''          FAIL
check yes "queue with no commits"       merge_group  'runs[bot]' ''          ''
check yes "commit without a number"     merge_group  'runs[bot]' ''          $'X (#1)\nY'
check yes "pull request without author" merge_group  'runs[bot]' ''          'X (#9)'
check yes "number only at the end"      merge_group  'runs[bot]' ''          'Fix (#1) and more'

[ "$fails" -eq 0 ] || exit 1
echo "ok"
