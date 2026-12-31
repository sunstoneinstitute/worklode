#!/usr/bin/env bash
# Fail unless Worklode holds an approval of exactly this revision, by somebody
# with the named role, that one person did not both ask for and give
# (WL-REQ-124). promote-prod.yml runs it before it touches anything. Every
# doubt is a no: a missing setting, a server that cannot be reached, an answer
# that is not the approvals, a review still open, an approval of another
# revision or by another role, an approval that names nobody who gave it.
#
# Usage: require-approval.sh <entity-kind> <entity-id> <revision> <required-role>
# Reads WORKLODE_URL and WORKLODE_TOKEN from the environment.
set -euo pipefail

refuse() {
    echo "::error::$*" >&2
    exit 1
}

kind="${1:-}" id="${2:-}" revision="${3:-}" role="${4:-}"
[ -n "$kind" ] && [ -n "$id" ] || refuse "Say which Worklode record carries the approval: its kind and its id."
[ -n "$revision" ] || refuse "Say which revision the approval must be about."
[ -n "$role" ] || refuse "Say which role the approval must come from."
[ -n "${WORKLODE_URL:-}" ] || refuse "WORKLODE_URL is not set, so the approval cannot be checked."
[ -n "${WORKLODE_TOKEN:-}" ] || refuse "There is no Worklode token, so the approval cannot be checked. The repository owner adds it as the secret WORKLODE_API_TOKEN of the prod environment."

answer="$(curl -fsS --max-time 30 --retry 2 -G "${WORKLODE_URL%/}/api/v1/approvals" \
    -H "Authorization: Bearer $WORKLODE_TOKEN" \
    --data-urlencode "entity_kind=$kind" \
    --data-urlencode "entity_id=$id" \
    --data-urlencode "state=all")" \
    || refuse "Worklode did not answer, so the approval of $kind $id cannot be checked. Try again when it is back."

# The server filters too. Filtering again keeps an answer to another question
# from passing as an answer to this one. A review nobody is named for was
# opened by Worklode itself, and so was one created by "worklode".
rows="$(jq -c --arg kind "$kind" --arg id "$id" --arg revision "$revision" --arg role "$role" '
    [.approvals[]
     | select(.entity_kind == $kind and .entity_id == $id)
     | select(if .review_kind == "impact"
              then .subject_revision | startswith($revision + "+")
              else .subject_revision == $revision end)
     | {review_kind, state, lane, by: (.resolving_actor // ""),
        counts: (.review_kind == "review" and .required_role == $role),
        alone: ((.created_by // "worklode") != "worklode" and .created_by == .resolving_actor)}]' <<<"$answer")" \
    || refuse "Worklode's answer could not be read, so the approval of $kind $id cannot be checked."

if ! jq -e 'any(.[]; .counts)' <<<"$rows" >/dev/null; then
    refuse "Nobody was asked to approve $kind $id at $revision as $role. Ask with: lode approval add $kind $id --lane prod --role $role --revision $revision"
fi
if ! jq -e 'all(.[]; .state == "approved")' <<<"$rows" >/dev/null; then
    open="$(jq -r '[.[] | select(.state != "approved")
        | (if .lane == "" then .review_kind else .lane end) + " is " + (.state | gsub("_"; " "))] | join(", ")' <<<"$rows")"
    refuse "$kind $id is not approved at $revision: $open. The reviewers decide it in Worklode."
fi
if ! jq -e 'any(.[]; .counts and .by != "")' <<<"$rows" >/dev/null; then
    refuse "Worklode does not say who approved $kind $id at $revision, so it does not count. Ask again: lode approval add $kind $id --lane prod-2 --role $role --revision $revision"
fi
if ! jq -e 'any(.[]; .counts and .by != "" and (.alone | not))' <<<"$rows" >/dev/null; then
    who="$(jq -r '[.[] | select(.counts and .by != "") | .by] | unique | join(" and ")' <<<"$rows")"
    refuse "$who asked for this approval and gave it too, so nobody else has looked at $kind $id. Somebody else asks for it: lode approval add $kind $id --lane prod-2 --role $role --revision $revision"
fi
echo "$kind $id is approved at $revision."
