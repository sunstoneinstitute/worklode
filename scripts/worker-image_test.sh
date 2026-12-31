#!/usr/bin/env bash
# Tests for worker-image.sh: its name follows the inputs and nothing else, and
# it builds only what is not there. A stand-in takes docker's place.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail() {
  echo "FAIL: $*" >&2
  exit 1
}

repo=$tmp/repo
mkdir -p "$repo"/{.worklode,scripts,cmd,docker/worker,internal,web/app,docs} "$tmp/bin"
cp "$here/worker-image.sh" "$repo/scripts/"
cd "$repo"
git init --quiet
echo '*.out' >.gitignore
for f in go.mod go.sum web/app/package.json .dockerignore .worklode/Dockerfile .worklode/config.toml scripts/tailwind.sha256 docker/worker/worker.sh cmd/a.go "internal/with space.go" docs/a.md; do
  echo "$f" >"$f"
done

# docker image inspect: is it in the list? docker build: note the call and the
# files that came in, and add the tag to the list.
cat >"$tmp/bin/docker" <<EOS
#!/usr/bin/env bash
touch "$tmp/images"
case \$1 in
image) grep -qxF "\$3" "$tmp/images" ;;
build)
  echo "\$*" >>"$tmp/builds"
  cat >"$tmp/context.tar"
  tar --list --file "$tmp/context.tar" >"$tmp/context"
  tar --list --verbose --file "$tmp/context.tar" >"$tmp/modes"
  while [ "\$1" != --tag ]; do shift; done
  echo "\$2" >>"$tmp/images"
  ;;
*) exit 1 ;;
esac
EOS
chmod +x "$tmp/bin/docker"
export PATH=$tmp/bin:$PATH
image() { scripts/worker-image.sh "$@"; }

first=$(image --print)
[[ $first =~ ^worklode-worker:[0-9a-f]{16}$ ]] || fail "odd name: $first"
[ ! -e "$tmp/builds" ] || fail "--print built something"

echo changed >docs/a.md
echo changed >.worklode/config.toml
echo built >cmd/a.out
[ "$(image --print)" = "$first" ] || fail "a file that is no input changed the name"
git add . && [ "$(image --print)" = "$first" ] || fail "staging changed the name"

chmod 600 go.mod && chmod 700 docker/worker/worker.sh
[ "$(image -- --network host)" = "$first" ] || fail "the options changed the name"
[ "$(image)" = "$first" ] || fail "the second call gave another name"
[ "$(wc -l <"$tmp/builds")" = 1 ] || fail "built more than once: $(cat "$tmp/builds")"
grep -q -- "--file .worklode/Dockerfile --target worker .*--network host" "$tmp/builds" || fail "called: $(cat "$tmp/builds")"
grep -qx "internal/with space.go" "$tmp/context" || fail "a file is missing: $(cat "$tmp/context")"
grep -q "^-rw-r--r-- .* go.mod$" "$tmp/modes" && grep -q "^-rwxr-xr-x .*worker.sh$" "$tmp/modes" || fail "modes of the checkout: $(cat "$tmp/modes")"
! grep -q "docs\|a.out\|config.toml" "$tmp/context" || fail "a file is not in the name: $(cat "$tmp/context")"

standin=$(image --target standin)
[ "$standin" = "${first/worker/standin}" ] || fail "odd name: $standin"
echo changed >"internal/with space.go"
second=$(image --print)
[ "$second" != "$first" ] || fail "a change to an input kept the name"
for f in .worklode/Dockerfile docker/worker/worker.sh go.mod scripts/tailwind.sha256; do
  echo changed >"$f"
  third=$(image --print)
  [ "$third" != "$second" ] || fail "a change to $f kept the name"
  second=$third
done
rm cmd/a.go
[ "$(image --print)" != "$second" ] || fail "removing an input kept the name"
! image --target other 2>/dev/null || fail "an unknown target was accepted"

echo ok
