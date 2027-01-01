#!/usr/bin/env bash
# Tests scripts/require-approval.sh against a local stand-in for Worklode: it
# passes only on an approval of the revision asked about, by the role asked
# about, that took two people, and refuses whenever it cannot tell.
set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/require-approval.sh"
WORK="$(mktemp -d)"
SERVER=
cleanup() {
    [ -z "$SERVER" ] || kill "$SERVER" 2>/dev/null || true
    rm -rf "$WORK"
}
trap cleanup EXIT

# Answers GET /api/v1/approvals with $WORK/answer and the status in
# $WORK/status, to the one right question from a caller with the token.
python3 - "$WORK" <<'PY' &
import http.server, pathlib, sys, urllib.parse
work = pathlib.Path(sys.argv[1])
class Worklode(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        url = urllib.parse.urlsplit(self.path)
        query = urllib.parse.parse_qs(url.query)
        status = int((work / "status").read_text())
        if self.headers.get("Authorization") != "Bearer wl_test":
            status = 401
        elif url.path != "/api/v1/approvals" or query != {"entity_kind": ["deliverable"], "entity_id": ["WL-DEL-3"], "state": ["all"]}:
            status = 404
        body = (work / "answer").read_bytes()
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *args):
        pass
server = http.server.HTTPServer(("127.0.0.1", 0), Worklode)
(work / "port.tmp").write_text(str(server.server_port))
(work / "port.tmp").rename(work / "port")
server.serve_forever()
PY
SERVER=$!
for _ in $(seq 100); do [ -s "$WORK/port" ] && break; sleep 0.1; done
[ -s "$WORK/port" ] || { echo "FAIL: the stand-in server did not start"; exit 1; }
URL="http://127.0.0.1:$(cat "$WORK/port")"

row() { # row <revision> <state> [review_kind] [lane] [id] [more fields]
    printf '{"entity_kind":"deliverable","entity_id":"%s","subject_revision":"%s","state":"%s","review_kind":"%s","lane":"%s"%s}' \
        "${5:-WL-DEL-3}" "$1" "$2" "${3:-review}" "${4:-}" "${6:-,\"required_role\":\"publishers\",\"created_by\":\"ann\",\"resolving_actor\":\"pat\"}"
}
approvals() { local IFS=,; printf '{"approvals":[%s]}' "$*"; }

fails=0
# check <pass|refuse> <words in the output> <name> <answer> [status]; the
# variables url, token and args override what the script is called with.
url="$URL" token=wl_test
args=(deliverable WL-DEL-3 abc publishers)
check() {
    local want="$1" words="$2" name="$3" out got=pass
    printf '%s' "$4" > "$WORK/answer"
    printf '%s' "${5:-200}" > "$WORK/status"
    out="$(WORKLODE_URL="$url" WORKLODE_TOKEN="$token" "$SCRIPT" "${args[@]}" 2>&1)" || got=refuse
    if [ "$got" = "$want" ] && [[ "$out" == *"$words"* ]]; then
        echo "ok: $name"
    else
        echo "FAIL: $name: $got, want $want saying \"$words\"; output: $out"
        fails=$((fails + 1))
    fi
}

check pass "is approved at abc" "one approval" "$(approvals "$(row abc approved)")"
check pass "is approved at abc" "older revisions do not matter" \
    "$(approvals "$(row abc approved)" "$(row old rejected)" "$(row "old+WL-DEL-1@v2" awaiting impact)")"
check pass "is approved at abc" "a confirmed impact question" \
    "$(approvals "$(row abc approved)" "$(row "abc+WL-DEL-1@v2" approved impact)")"
check refuse "Nobody was asked" "no approval at all" '{"approvals":[]}'
check refuse "Nobody was asked" "an approval of another revision" "$(approvals "$(row abcd approved)")"
check refuse "Nobody was asked" "an approval of another record" "$(approvals "$(row abc approved review "" WL-DEL-4)")"
check refuse "Nobody was asked" "only an impact question" "$(approvals "$(row "abc+WL-DEL-1@v2" approved impact)")"
check refuse "legal is awaiting" "one of two reviews still open" \
    "$(approvals "$(row abc approved)" "$(row abc awaiting review legal)")"
check refuse "review is changes requested" "changes requested" "$(approvals "$(row abc changes_requested)")"
check refuse "review is rejected" "rejected" "$(approvals "$(row abc rejected)")"
check refuse "impact is awaiting" "an open impact question" \
    "$(approvals "$(row abc approved)" "$(row "abc+WL-DEL-1@v2" awaiting impact)")"
by_role=',"required_role":"publishers","created_by":'
check pass "is approved at abc" "asked for by the system" \
    "$(approvals "$(row abc approved review "" "" "$by_role\"worklode\",\"resolving_actor\":\"pat\"")")"
check pass "is approved at abc" "an extra review without a role" \
    "$(approvals "$(row abc approved)" "$(row abc approved review extra "" ',"created_by":"pat","resolving_actor":"pat"')")"
check refuse "asked to approve deliverable WL-DEL-3 at abc as publishers" "a review with no role" \
    "$(approvals "$(row abc approved review "" "" ',"created_by":"ann","resolving_actor":"pat"')")"
check refuse "asked to approve deliverable WL-DEL-3 at abc as publishers" "a review of another role" \
    "$(approvals "$(row abc approved review "" "" ',"required_role":"editors","created_by":"ann","resolving_actor":"pat"')")"
check refuse "pat asked for this approval and gave it too" "one person did both" \
    "$(approvals "$(row abc approved review "" "" "$by_role\"pat\",\"resolving_actor\":\"pat\"")")"
check refuse "does not say who approved deliverable WL-DEL-3" "nobody is on record as the approver" \
    "$(approvals "$(row abc approved review "" "" "$by_role\"ann\"")")"
check refuse "does not say who approved deliverable WL-DEL-3" "an empty approver, asked for by the system" \
    "$(approvals "$(row abc approved review "" "" "$by_role\"worklode\",\"resolving_actor\":\"\"")")"
check refuse "ann asked for this approval and gave it too" "one approval without an approver, one by who asked for it" \
    "$(approvals "$(row abc approved review "" "" "$by_role\"ann\"")" "$(row abc approved review prod-2 "" "$by_role\"ann\",\"resolving_actor\":\"ann\"")")"
check pass "is approved at abc" "asked for again and given, beside one without an approver" \
    "$(approvals "$(row abc approved)" "$(row abc approved review prod "" "$by_role\"ann\",\"resolving_actor\":null")")"
check pass "is approved at abc" "an extra review from GitHub by an account Worklode does not know" \
    "$(approvals "$(row abc approved)" "$(row abc approved review extra "" ',"created_by":null,"resolving_actor":null')")"
check refuse "extra is awaiting" "an open review beside the right one" \
    "$(approvals "$(row abc approved)" "$(row abc awaiting review extra "" ',"created_by":"ann"')")"
check refuse "could not be read" "an answer without approvals" '{}'
check refuse "could not be read" "a login page" '<!doctype html>'
check refuse "Nobody was asked" "an empty answer" ''
check refuse "did not answer" "a refused question" '{"error":"no"}' 422
check refuse "did not answer" "a broken server" "$(approvals "$(row abc approved)")" 500

token=wl_wrong
check refuse "did not answer" "a wrong token" "$(approvals "$(row abc approved)")"
token=
check refuse "WORKLODE_API_TOKEN" "no token" "$(approvals "$(row abc approved)")"
token=wl_test url=
check refuse "WORKLODE_URL" "no server address" "$(approvals "$(row abc approved)")"
url="$URL"
args=(deliverable WL-DEL-3)
check refuse "which revision" "no revision" "$(approvals "$(row "" approved)")"
args=("" "" abc publishers)
check refuse "which Worklode record" "no record" "$(approvals "$(row abc approved)")"
args=(deliverable WL-DEL-3 abc)
check refuse "which role" "no role" "$(approvals "$(row abc approved)")"
args=(deliverable WL-DEL-3 abc publishers)
kill "$SERVER" && wait "$SERVER" 2>/dev/null || true
SERVER=
check refuse "did not answer" "Worklode cannot be reached" "$(approvals "$(row abc approved)")"

[ "$fails" -eq 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"
