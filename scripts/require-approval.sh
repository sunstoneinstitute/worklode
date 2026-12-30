#!/usr/bin/env bash
# Fail unless Worklode holds an approval of exactly this revision (WL-REQ-124).
# promote-prod.yml runs it before it touches anything. Every doubt is a no: a
# missing setting, a server that cannot be reached, an answer that is not the
# approvals, a review still open, an approval of another revision.
#
# Usage: require-approval.sh <entity-kind> <entity-id> <revision>
# Reads WORKLODE_URL and WORKLODE_TOKEN from the environment.
set -euo pipefail

refuse() {
    echo "::error::$*" >&2
    exit 1
}

kind="${1:-}" id="${2:-}" revision="${3:-}"
[ -n "$kind" ] && [ -n "$id" ] || refuse "Say which Worklode record carries the approval: its kind and its id."
[ -n "$revision" ] || refuse "Say which revision the approval must be about."
[ -n "${WORKLODE_URL:-}" ] || refuse "WORKLODE_URL is not set, so the approval cannot be checked."
[ -n "${WORKLODE_TOKEN:-}" ] || refuse "There is no Worklode token, so the approval cannot be checked. The repository owner adds it as the secret WORKLODE_API_TOKEN of the prod environment."

answer="$(curl -fsS --max-time 30 --retry 2 -G "${WORKLODE_URL%/}/api/v1/approvals" \
    -H "Authorization: Bearer $WORKLODE_TOKEN" \
    --data-urlencode "entity_kind=$kind" \
    --data-urlencode "entity_id=$id" \
    --data-urlencode "state=all")" \
    || refuse "Worklode did not answer, so the approval of $kind $id cannot be checked. Try again when it is back."

# The server filters too. Filtering again keeps an answer to another question
# from passing as an answer to this one.
rows="$(jq -c --arg kind "$kind" --arg id "$id" --arg revision "$revision" '
    [.approvals[]
     | select(.entity_kind == $kind and .entity_id == $id)
     | select(if .review_kind == "impact"
              then .subject_revision | startswith($revision + "+")
              else .subject_revision == $revision end)
     | {review_kind, state, lane}]' <<<"$answer")" \
    || refuse "Worklode's answer could not be read, so the approval of $kind $id cannot be checked."

if ! jq -e 'any(.[]; .review_kind == "review")' <<<"$rows" >/dev/null; then
    refuse "Nobody was asked to approve $kind $id at $revision. Ask with: lode approval add $kind $id --revision $revision"
fi
if ! jq -e 'all(.[]; .state == "approved")' <<<"$rows" >/dev/null; then
    open="$(jq -r '[.[] | select(.state != "approved")
        | (if .lane == "" then .review_kind else .lane end) + " is " + (.state | gsub("_"; " "))] | join(", ")' <<<"$rows")"
    refuse "$kind $id is not approved at $revision: $open. The reviewers decide it in Worklode."
fi
echo "$kind $id is approved at $revision."
