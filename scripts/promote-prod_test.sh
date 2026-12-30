#!/usr/bin/env bash
# Tests the approval steps of .github/workflows/promote-prod.yml: which role
# has to approve each kind of record, and that dev is compared with what was
# approved before anything is copied. The steps are read out of the workflow
# rather than copied, so this runs what the release runs.
set -euo pipefail

WORKFLOW="$(cd "$(dirname "$0")/.." && pwd)/.github/workflows/promote-prod.yml"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

fails=0
fail() { echo "FAIL: $*"; fails=$((fails + 1)); }

# Prints the shell of the promote job's step with this name.
step() {
    python3 - "$WORKFLOW" "$1" <<'PY'
import sys, textwrap
lines = open(sys.argv[1]).read().split("\n")
at = lines.index("      - name: " + sys.argv[2])
end = next((i for i in range(at + 1, len(lines)) if lines[i].startswith("      - ")), len(lines))
run = lines.index("        run: |", at, end)
body = []
for line in lines[run + 1:end]:
    if line.strip() and not line.startswith("          "):
        break
    body.append(line)
print(textwrap.dedent("\n".join(body)))
PY
}

# A repository whose origin says what runs on dev.
export GIT_CONFIG_GLOBAL=/dev/null GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.org GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.org
git init -q -b main "$WORK/origin"
mkdir -p "$WORK/origin/scripts"
cat > "$WORK/origin/scripts/require-approval.sh" <<'SH'
#!/usr/bin/env bash
echo "asked for $*"
SH
chmod +x "$WORK/origin/scripts/require-approval.sh"
git -C "$WORK/origin" add .
git -C "$WORK/origin" commit -qm first
deploy() { # deploy <tag>
    git -C "$WORK/origin" checkout -q -B last-deploy/dev main
    mkdir -p "$WORK/origin/deploy/overlays/hzdev"
    printf 'images:\n  - name: worklode\n    newTag: "%s"\n' "$1" > "$WORK/origin/deploy/overlays/hzdev/kustomization.yaml"
    git -C "$WORK/origin" add .
    git -C "$WORK/origin" commit -qm "deploy $1"
    git -C "$WORK/origin" checkout -q main
}
commit="$(git -C "$WORK/origin" rev-parse main)"
approved="$(git -C "$WORK/origin" rev-parse --short main)"
deploy "$approved"
git clone -q "$WORK/origin" "$WORK/clone"

# Every kind the form offers is approved by a role of the shipped review flow
# that the workflow itself names.
require="$(step "Require the approval of what runs on dev")"
roles="$(sed -n 's/.*"role": "\([a-z-]*\)".*/\1/p' "$(dirname "$WORKFLOW")/../../internal/api/approvalflows/story.json")"
kinds="$(sed -n '/^      approval-kind:/,/^      approval-id:/s/^          - //p' "$WORKFLOW")"
[ -n "$kinds" ] || fail "the form offers no kind of record"
approve() { # approve <kind>: runs the step, its output in $out
    out="$(cd "$WORK/clone" && APPROVAL_KIND="$1" APPROVAL_ID=WL-DEL-3 GITHUB_OUTPUT="$WORK/output" bash -e -c "$require" 2>&1)"
}
for kind in $kinds; do
    if ! approve "$kind"; then
        fail "$kind: $out"
        continue
    fi
    role="${out##* }"
    [[ "$out" == "asked for $kind WL-DEL-3 $commit "* ]] || fail "$kind asks for: $out"
    grep -qx -- "$role" <<<"$roles" || fail "$kind is approved by '$role', which is no role of the story flow"
done
if approve milestone; then fail "an unknown kind of record passes: $out"; fi
sed -n '/^    inputs:/,/^permissions:/p' "$WORKFLOW" | grep -qi role && fail "whoever starts the workflow can choose the role"

# Dev is compared right before the image is copied.
before="Check that dev still runs what was approved"
order="$(grep -n "      - name: \(${before}\|Promote image to hzprod\|Check that the approved image was promoted\)$" "$WORKFLOW" | sed 's/.*name: //')"
[ "$order" = "$before
Promote image to hzprod
Check that the approved image was promoted" ] || fail "the steps run in this order: $order"
next="$(sed -n "/- name: ${before}$/,\$p" "$WORKFLOW" | sed -n 's/^      - name: //p' | sed -n 2p)"
[ "$next" = "Promote image to hzprod" ] || fail "'$next' runs between the comparison and the copy"

compare="$(step "$before")"
still() { (cd "$WORK/clone" && APPROVED_TAG="$approved" bash -e -c "$compare" 2>&1); }
out="$(still)" || fail "dev did not move, and still: $out"
deploy abc1234
if out="$(still)"; then
    fail "dev moved on after the approval, and nothing stops the copy: $out"
elif [[ "$out" != *"abc1234"*"Nothing was copied"* ]]; then
    fail "dev moved on, and the step says: $out"
fi

[ "$fails" -eq 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"
