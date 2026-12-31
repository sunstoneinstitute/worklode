#!/usr/bin/env bash
# Tests agent_change in .github/workflows/pr-checks.yml: which pull requests and
# merge-queue builds are an unattended agent's, and so stay off hel01 (WL-1860).
#
# The functions are read out of the workflow, so this tests what CI runs. `gh`
# is a stand-in that runs the real --jq filter over $TITLES and $PULLS.
set -euo pipefail

WORKFLOW="$(dirname "$0")/../.github/workflows/pr-checks.yml"
for f in agent_pr agent_change; do
    body="$(sed -n "/^          $f() {/,/^          }\$/p" "$WORKFLOW")"
    [ -n "$body" ] || { echo "FAIL: $f not found in $WORKFLOW"; exit 1; }
    eval "$body"
done

gh() { # gh api [--paginate] <path> --jq <filter>
    local out n all=no
    [ "$2" != --paginate ] || { all=yes; set -- "$1" "${@:3}"; }
    case "$2" in
        */compare/*) [ "$TITLES" != FAIL ] || return 1
            out=$(jq -n --arg t "$TITLES" '{commits: [$t | split("\n")[] | {commit: {message: (. + "\n\nmore")}}]}') ;;
        # GitHub lists 250 commits at most, and a page of them without --paginate.
        */pulls/*/commits*) n=${2%/commits*}
            out=$(jq -e --arg n "${n##*/}" --arg all "$all" '.[$n].messages // ["Fix it"] | if . == "FAIL" then empty else
                .[:if $all == "yes" then 250 else 100 end][] | {commit: {message: .}} end' <<<"$PULLS" | jq -s .)
            [ "$out" != "[]" ] || return 1 ;;
        */pulls/*) out=$(jq -e --arg n "${2##*/}" '.[$n] // empty | {head: {ref: "fix", sha: "c1"}, commits: (.messages // [1] | length)} * .' <<<"$PULLS") || return 1 ;;
        *) return 1 ;;
    esac
    jq -r "$4" <<<"$out"
}

REPO=o/r MG_BASE_SHA=a MG_HEAD_SHA=b
PULLS='{
  "1":  {"user": {"login": "ann"}, "body": null},
  "2":  {"user": {"login": "runs[bot]"}, "body": "An agent wrote this."},
  "3":  {"user": {"login": "bob"}, "body": "A run of the tests.\r\n\r\nWorklode-Task: WL-3"},
  "4":  {"user": {"login": "ann"}, "body": "An agent wrote this.\r\n\r\nWorklode-Run: 12"},
  "5":  {"user": {"login": "runsb"}, "body": ""},
  "6":  {"user": null, "body": "The account is gone."},
  "7":  {"user": {"login": "bob"}, "body": "CI looks for `Worklode-Run: <number>` in the text."},
  "8":  {"user": {"login": "$(touch pwned)"}, "body": "$(touch pwned) `touch pwned` \\\""},
  "10": {"user": {"login": "Worklode-Run"}, "body": "Nothing."},
  "11": {"user": {"login": "ann"}, "body": null, "messages": ["Fix it\n\nWorklode-Task: WL-3", "Tidy up"]},
  "12": {"user": {"login": "ann"}, "body": null, "messages": ["Tidy up", "Fix it\n\nWorklode-Task: WL-3\nWorklode-Run: 12", "Tidy up more"]},
  "13": {"user": {"login": "ann"}, "body": null, "head": {"ref": "worklode/saved/WL-3-fix", "sha": "c1"}},
  "14": {"user": {"login": "ann"}, "body": null, "head": {"ref": "ann/worklode/saved/WL-3-fix", "sha": "c1"}},
  "15": {"user": {"login": "ann"}, "body": null, "messages": "FAIL", "commits": 1},
  "16": {"user": {"login": "ann"}, "body": null, "commits": 0},
  "17": {"user": {"login": "ann"}, "body": null, "head": null},
  "18": {"user": {"login": "ann"}, "body": null, "head": {"ref": "fix", "sha": "c2"}}
}'
PULLS=$(jq '
  .["20"] = {user: {login: "ann"}, messages: [range(250) | "Step \(.)"]} |
  .["21"] = {user: {login: "ann"}, messages: [range(251) | "Step \(.)"]} |
  .["22"] = {user: {login: "ann"}, messages: ([range(199) | "Step \(.)"] + ["Fix it\n\nWorklode-Run: 12"])}' <<<"$PULLS")
fails=0
check() { # want name event app number titles
    local want=$1 name=$2 got=no
    GITHUB_EVENT_NAME=$3 AGENT_APP=$4 PR_NUMBER=$5 TITLES=$6 PR_HEAD_SHA=c1
    if agent_change; then got=yes; fi
    if [ "$got" != "$want" ]; then
        echo "FAIL: $name — want $want, got $got"
        fails=$((fails + 1))
    fi
}

for app in '' 'runs[bot]'; do
    with="with the App '$app'"
    check no  "a person's pull request $with"      pull_request "$app" 1 ''
    check no  "a person's, with a task $with"      pull_request "$app" 3 ''
    check no  "a look-alike login $with"           pull_request "$app" 5 ''
    check yes "a run with a person's token $with"  pull_request "$app" 4 ''
    check yes "a person quotes the marker $with"   pull_request "$app" 7 ''
    check yes "it has no author $with"             pull_request "$app" 6 ''
    check yes "it cannot be read $with"            pull_request "$app" 9 ''
    check no  "shell in the text $with"            pull_request "$app" 8 ''
    check no  "a login like the marker $with"      pull_request "$app" 10 ''
    check no  "a person's commits $with"           pull_request "$app" 11 ''
    check yes "a person opens it on a run's commits $with" pull_request "$app" 12 ''
    check yes "a person opens it on a saved copy $with"    pull_request "$app" 13 ''
    check no  "a branch named like a saved copy $with"     pull_request "$app" 14 ''
    check yes "its commits cannot be read $with"   pull_request "$app" 15 ''
    check yes "it has no commits $with"            pull_request "$app" 16 ''
    check yes "its branch is gone $with"           pull_request "$app" 17 ''
    check yes "an old build, run again $with"      pull_request "$app" 18 ''
    check no  "as many commits as GitHub lists $with" pull_request "$app" 20 ''
    check yes "more commits than GitHub lists $with"  pull_request "$app" 21 ''
    check yes "a run's commit on the second page $with" pull_request "$app" 22 ''
    check yes "queue with a run's commits $with"   merge_group  "$app" '' $'X (#1)\nY (#12)'
    check yes "queue with a saved copy $with"      merge_group  "$app" '' $'X (#13)\nY (#1)'
    check no  "queue of people's changes $with"    merge_group  "$app" '' $'X (#1)\nY (#3)'
    check yes "queue with a run's $with"           merge_group  "$app" '' $'X (#1)\nY (#4)\nZ (#3)'
    check yes "queue that cannot be read $with"    merge_group  "$app" '' FAIL
    check yes "queue with no commits $with"        merge_group  "$app" '' ''
    check yes "commit without a number $with"      merge_group  "$app" '' $'X (#1)\nY'
    check yes "number of nothing $with"            merge_group  "$app" '' 'X (#9)'
    check yes "number only at the end $with"       merge_group  "$app" '' 'Fix (#1) and more'
done
# The App's own, should the marker be missing.
check yes "the App's pull request"      pull_request 'runs[bot]' 2 ''
check yes "queue with one of the App's" merge_group  'runs[bot]' '' $'X (#1)\nY (#2)\nZ (#3)'
[ ! -e pwned ] || { echo "FAIL: the text of a pull request was run"; fails=$((fails + 1)); }

[ "$fails" -eq 0 ] || exit 1
echo "ok"
