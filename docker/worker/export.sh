#!/usr/bin/env bash
# Write everything an agent made as a git bundle on standard output:
#
#   export.sh <workspace> <branch> <base commit> <empty scratch directory>
#
#   refs/heads/<branch>      the task branch
#   refs/worklode/snapshot   a commit of the files the agent had not committed,
#                            on top of what its worktree stood on. Absent when
#                            the worktree is clean. When its parent is not the
#                            branch's head, the agent was in the middle of a
#                            rebase: keep it, but do not build on it.
#   refs/worklode/other/*    anything else that exists only here: other
#                            branches, stashes, a half-done rebase, other
#                            worktrees
#
# The bundle builds on the parents of <base commit>, the commit the sandbox
# started from, so it stays small. Whoever reads it must have those.
#
# The workspace is read, never written, and never trusted. No git command here
# uses its repository: they use two of our own, which borrow its objects. So
# its config, hooks, filters and index are never consulted, and a broken config,
# index or rebase does not get in the way.
set -euo pipefail
export LC_ALL=C

ws=$(realpath "$1") branch=$2 base=$3 scratch=$4
max=50M # an untracked file larger than this is build output, and too big for GitHub

while read -r v; do unset "$v"; done < <(compgen -v GIT_ || true)
export HOME=$scratch GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=Worklode GIT_AUTHOR_EMAIL=worklode@localhost
export GIT_COMMITTER_NAME=Worklode GIT_COMMITTER_EMAIL=worklode@localhost

theirs=$scratch/theirs.git ours=$scratch/ours.git
for repo in "$theirs" "$ours"; do
  git init --quiet --bare --template= "$repo"
  mkdir -p "$repo/objects/info" "$repo/info"
  echo "$ws/.git/objects" >"$repo/objects/info/alternates"
  git -C "$repo" config core.commitGraph false
  git -C "$repo" config core.multiPackIndex false
  git -C "$repo" config core.logAllRefUpdates false
done
# Their refs, readable without their config.
rm -rf "$theirs/refs"
cp -RP "$ws/.git/refs" "$theirs/refs"
mkdir -p "$theirs/refs/heads"
cp "$ws/.git/packed-refs" "$theirs/" 2>/dev/null || true

commit_of() { # <ref or sha>: the commit it names, or nothing
  git --git-dir="$theirs" rev-parse --quiet --verify --end-of-options "$1^{commit}" 2>/dev/null || true
}
keep() { # <ref> <sha>
  git --git-dir="$ours" update-ref "$1" "$2"
}
safe() { # a ref component out of any name
  tr -c 'A-Za-z0-9_/-' '-' <<<"${1:0:120}" | tr -d '\n' | sed 's|^[-/]*||; s|[-/]*$||'
}

# --- worktrees --------------------------------------------------------------

# Parallel arrays: directory, administrative directory, commit it stands on.
dirs=("$ws") admins=("$ws/.git")
for admin in "$ws"/.git/worktrees/*/; do
  [ -f "$admin/gitdir" ] || continue
  dir=$(realpath -q "$(dirname "$(<"$admin/gitdir")")") || continue
  # A planted path must not make us read outside the workspace.
  [ -d "$dir" ] && [[ $dir == "$ws"/* ]] || continue
  dirs+=("$dir") admins+=("${admin%/}")
done
heads=()
task=
for i in "${!dirs[@]}"; do
  admin=${admins[$i]}
  head=$(head -c 1000 "$admin/HEAD" 2>/dev/null | tr -d '\0' | head -n 1) || head=
  on=${head#ref: }
  # A branch being rebased is not in HEAD.
  for f in rebase-merge/head-name rebase-apply/head-name; do
    [ -f "$admin/$f" ] && on=$(<"$admin/$f")
  done
  heads+=("$(commit_of "${head#ref: }")")
  [ "$on" = "refs/heads/$branch" ] && task=$i
done
# Nobody stands on the branch: take the first linked worktree, else the clone.
[ -n "$task" ] || task=$((${#dirs[@]} > 1))

tip=$(commit_of "refs/heads/$branch")
[ -n "$tip" ] || tip=${heads[$task]} # renamed or deleted: where its worktree stands
[ -n "$tip" ] || tip=$(commit_of "$base")
[ -n "$tip" ] || { echo "export: no commit to be found in $ws" >&2; exit 1; }
keep "refs/heads/$branch" "$tip"

# --- uncommitted files --------------------------------------------------------

# What git would not show the agent as untracked, and the other worktrees.
{
  head -c 100000 "$ws/.git/info/exclude" 2>/dev/null | tr -d '\0' || true
  echo
  for dir in "${dirs[@]:1}"; do echo "/${dir#"$ws"/}/"; done
} >"$ours/info/exclude"

snapshot() { # <directory> <administrative directory> <parent>: a commit, or nothing when clean
  local dir=$1 admin=$2 parent=$3 left_out='' path meta sha
  local -x GIT_DIR=$ours GIT_WORK_TREE=$dir GIT_INDEX_FILE=$scratch/index
  rm -f "$GIT_INDEX_FILE"
  cd "$dir"
  git read-tree "$parent"
  # Submodules are left as they were: git would run another git inside them,
  # under their own config.
  local spec=(.)
  while IFS= read -r -d '' path; do spec+=(":(exclude,literal)$path"); done \
    < <(git ls-files -z --format='%(objectmode) %(path)' | sed -zn 's/^160000 //p')
  git -c advice.addEmbeddedRepo=false add --all --ignore-errors -- "${spec[@]}" ||
    echo "export: some files of $dir could not be read" >&2
  # Files the agent staged although they are ignored.
  if cp "$admin/index" "$scratch/staged" 2>/dev/null; then
    GIT_INDEX_FILE=$scratch/staged git ls-files -z --format='%(objectmode) %(path)' 2>/dev/null |
      sed -z '/^160000 /d; s/^[0-7]* //' |
      git update-index --add --remove -z --stdin 2>/dev/null || true
  fi
  if [ -n "$(find . -name .git -prune -o -type f -size +"$max" -print -quit 2>/dev/null)" ]; then
    while IFS= read -r -d '' meta && IFS= read -r -d '' path; do
      sha=$(cut -d ' ' -f 4 <<<"$meta")
      if [ "$(git cat-file -s "$sha")" -gt $((${max%M} << 20)) ]; then
        git update-index --force-remove -- "$path"
        left_out+=$'\n'"Left out, over $max: ${path//$'\n'/ }"
      fi
    done < <(git diff-index --cached --diff-filter=A --no-renames --raw --no-abbrev -z "$parent")
  fi
  local tree
  tree=$(git write-tree)
  [ "$tree" != "$(git rev-parse "$parent^{tree}")" ] || return 0
  git commit-tree "$tree" -p "$parent" -m "Uncommitted work of an unattended agent$left_out"
}

for i in "${!dirs[@]}"; do
  name=$(safe "$(basename "${dirs[$i]}")")
  [ -n "${heads[$i]}" ] || heads[i]=$tip
  if [ "$i" = "$task" ]; then
    ref=refs/worklode/snapshot
  else
    ref=refs/worklode/other/worktree-$i-$name
  fi
  commit=$(snapshot "${dirs[$i]}" "${admins[$i]}" "${heads[$i]}") ||
    { echo "export: could not save ${dirs[$i]}" >&2; [ "$i" != "$task" ] || exit 1; }
  [ -z "$commit" ] || keep "$ref" "$commit"
done

# --- commits no branch above reaches --------------------------------------------

kept() { # <sha>: whether the bundle will hold it anyway, or the runner has it
  local ref
  while read -r ref; do
    git --git-dir="$ours" merge-base --is-ancestor "$1" "$ref" 2>/dev/null && return 0
  done < <(git --git-dir="$ours" for-each-ref --format='%(objectname)'; commit_of "$base")
  return 1
}
other() { # <name> <ref or sha>
  local sha ref n=''
  sha=$(commit_of "$2")
  if [ -z "$sha" ] || kept "$sha"; then return 0; fi
  ref=refs/worklode/other/$(safe "$1")
  # Two names can come out of `safe` the same. No name is worth losing the rest.
  until git --git-dir="$ours" update-ref "$ref${n:+-$n}" "$sha" '' 2>/dev/null; do
    n=$((n + 1))
    [ "$n" -lt 100 ] || { echo "export: could not keep $sha" >&2; return 0; }
  done
}
for i in "${!dirs[@]}"; do
  [ -z "${heads[$i]}" ] || other "head-$i" "${heads[$i]}"
  for f in rebase-merge/autostash rebase-apply/autostash; do
    [ -f "${admins[$i]}/$f" ] && other "autostash-$i" "$(head -c 64 "${admins[$i]}/$f" | tr -dc 0-9a-f)"
  done
done
other stash refs/stash
while read -r ref; do
  other "$ref" "$ref"
done < <(git --git-dir="$theirs" for-each-ref --count=200 --format='%(refname)' refs/heads 2>/dev/null)

# --- the bundle ----------------------------------------------------------------

# Leave out the history below the newest commit that the base and every ref
# share. That commit itself stays in: git refuses an empty bundle, and drops a
# ref whose commit is left out.
git --git-dir="$ours" symbolic-ref HEAD refs/worklode/none
mapfile -t tips < <(git --git-dir="$ours" for-each-ref --format='%(objectname)')
shared=$(git --git-dir="$ours" merge-base --octopus "$base" "${tips[@]}" 2>/dev/null) || shared=
git --git-dir="$ours" bundle create --quiet - --all ${shared:+--not "$shared^@"}
