#!/usr/bin/env bash
# Print the name of the worker image that this checkout implies, and build it
# when this Docker daemon does not have it yet:
#
#   scripts/worker-image.sh [--print] [--target standin] [-- <docker build options>]
#
# The tag is a digest over everything that goes into the image (WL-REQ-28):
# .worklode/Dockerfile, which holds the digests of the images it starts from, the
# files that pin versions, and the sources. So a name always means the same
# contents, and an image is built once. `--print` only says the name.
# `--target standin` is the image with a stand-in for the agent.
#
# It only ever adds images, and each has the label worklode.image. To delete the
# ones no container uses, and nothing else:
#
#   docker image prune --all --filter label=worklode.image
#
# Docker is found the usual way, so DOCKER_HOST picks the daemon. The options
# after -- are for reaching the network, such as a proxy. They are not in the
# name, so they must not change what goes into the image.
set -euo pipefail
export LC_ALL=C

target=worker print=
while [ $# -gt 0 ]; do
  case $1 in
  --print) print=1 ;;
  --target) target=$2 && shift ;;
  --) shift && break ;;
  *) echo "worker-image: unknown option $1" >&2 && exit 2 ;;
  esac
  shift
done
case $target in worker | standin) ;; *) echo "worker-image: no target $target" >&2 && exit 2 ;; esac

cd "$(dirname "${BASH_SOURCE[0]}")/.."
# What the Dockerfile copies, and the pins WL-REQ-28 names. Files that git ignores would make two checkouts of
# one commit differ, so the build gets exactly the files counted here.
inputs=(.dockerignore .worklode/Dockerfile cmd docker go.mod go.sum internal scripts/tailwind.sha256 web/app/package.json)
files() { git ls-files -z --cached --others --exclude-standard -- "${inputs[@]}" | sort -zu | while IFS= read -r -d '' f; do
  [ ! -e "$f" ] || printf '%s\0' "$f"
done; }
digest=$(files | xargs -0 sha256sum | sha256sum)
image=worklode-$target:${digest:0:16}

if [ -z "$print" ] && ! docker image inspect "$image" >/dev/null 2>&1; then
  # Modes as git knows them: with those of a checkout made under a strict umask
  # the agent's user could read none of its scripts.
  files | tar --create --null --files-from=- --mode=a=rX,u+w |
    docker build --file .worklode/Dockerfile --target "$target" --tag "$image" \
      --label "worklode.image=$target" "$@" - >&2
fi
echo "$image"
