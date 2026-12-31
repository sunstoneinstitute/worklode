#!/usr/bin/env bash
# The entry point of a sandbox: one agent, one task, one launch.
#
# What is not secret comes in the environment. The rest comes on standard
# input, so that `docker inspect` never shows it: KEY=VALUE pairs, an empty
# item, and the prompt, each ended by a NUL. WORKLODE_INPUT names a file to read
# it from instead (a mounted Secret, in a pod).
#
# The last thing it does is write the Result (runner.Result). A crash at any
# point before that leaves none, which is how the runner tells the two apart.
#
# The agent has no credential for GitHub. The runner pushes, opens the pull
# request and submits the task.
set -euo pipefail

workspace=${WORKLODE_WORKSPACE:-/workspace}
scratch=${WORKLODE_SCRATCH:-/scratch}
socket=${WORKLODE_SOCKET:-/run/meter/meter.sock}
task=$WORKLODE_TASK
branch=$WORKLODE_BRANCH
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
result=$workspace/.git/.worklode-result
log=$workspace/.git/worklode-agent.log

die() {
  echo "worker: $*" >&2
  exit 1
}

# --- input ------------------------------------------------------------------

if [ -n "${WORKLODE_INPUT:-}" ]; then
  exec <"$WORKLODE_INPUT"
fi
pair=
while IFS= read -r -d '' pair || die "the input ended early"; do
  [ -n "$pair" ] || break
  export "${pair?}"
done
IFS= read -r -d '' prompt || die "the input ended early"
# The launcher waits for this line, then lets go of our standard input.
echo ready

rm -f "$result"
exec >>"$log" 2>&1 </dev/null
echo "worker: $WORKLODE_PURPOSE $task on $branch, $(date -u +%FT%TZ)"

# --- surroundings -----------------------------------------------------------

export HOME=$scratch/home TMPDIR=$scratch/tmp CLAUDE_CODE_TMPDIR=$scratch/tmp
mkdir -p "$HOME" "$TMPDIR"
# The hooks of agents that look for them at home, installed at image build.
[ ! -d "$here/home" ] || cp -R "$here/home/." "$HOME/"

# The sandbox has no network. This forwards a port on 127.0.0.1 to the meter's
# socket, which is the only way out: requests to the port itself are for the
# model, everything else uses it as a proxy.
python3 "$here/forward.py" "$socket" "$scratch/port" &
for _ in {1..100}; do
  [ -s "$scratch/port" ] && break
  sleep 0.1
done
[ -s "$scratch/port" ] || die "the forwarder did not start"
meter=http://127.0.0.1:$(<"$scratch/port")

# What the meter needs an agent to have, as meter.AgentEnv lists it. Two of
# them come from the launcher: ANTHROPIC_AUTH_TOKEN and
# CLAUDE_CODE_MAX_OUTPUT_TOKENS. TestEnvironmentIsTheMeters compares the two.
export ANTHROPIC_BASE_URL=$meter
export HTTP_PROXY=$meter HTTPS_PROXY=$meter http_proxy=$meter https_proxy=$meter
export NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost
export CLAUDE_CODE_RETRY_WATCHDOG=1 CLAUDE_CODE_DISABLE_FAST_MODE=1
export CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK=1 FORCE_PROMPT_CACHING_5M=1
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_AUTOUPDATER=1

# Packages come from the meter too, as meter.PackageEnv lists it. An image may
# bring a directory of Go modules, which is asked first.
packages=$meter/packages
case ${GOPROXY:-} in
  file://*) export GOPROXY=${GOPROXY%%,*},$packages/go ;;
  *) export GOPROXY=$packages/go ;;
esac
export GOSUMDB=off
export npm_config_registry=$packages/npm/ pnpm_config_registry=$packages/npm/
export pnpm_config_minimum_release_age=0
export npm_config_audit=false npm_config_fund=false npm_config_update_notifier=false
export PIP_INDEX_URL=$packages/pypi/simple/ UV_DEFAULT_INDEX=$packages/pypi/simple/
export PIP_DISABLE_PIP_VERSION_CHECK=1

# Our own additions. Node's fetch reads no proxy settings without the first.
export NODE_USE_ENV_PROXY=1 CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1
# The small model for work in the background is another one unless this says
# otherwise, and the meter refuses a model it has no price for.
[ -z "${ANTHROPIC_MODEL:-}" ] || export ANTHROPIC_DEFAULT_HAIKU_MODEL=$ANTHROPIC_MODEL
# A test suite outlasts the two minutes a command gets by default.
export BASH_DEFAULT_TIMEOUT_MS=900000 BASH_MAX_TIMEOUT_MS=3600000
# The hook that reports the end of a session gets 1.5 seconds by default, less
# than lode-hook gives the server to answer.
export CLAUDE_CODE_SESSIONEND_HOOKS_TIMEOUT_MS=5000

# An image may carry services the project's tests need.
if command -v worklode-services >/dev/null; then
  worklode-services "$scratch"
fi

# --- enter the task (WL-REQ-30) -----------------------------------------------

git config --global safe.directory '*'
git config --global user.name "${GIT_AUTHOR_NAME:-Worklode}"
git config --global user.email "${GIT_AUTHOR_EMAIL:-worklode@localhost}"

# The clone stands on the task branch, and git lets a branch be checked out
# once. Step off it so that `lode work next` can attach its worktree, and take
# along any uncommitted work the last agent left.
cd "$workspace"
stashed=
if [ -n "$(git status --porcelain)" ]; then
  git stash push --quiet --include-untracked
  stashed=1
fi
git checkout --quiet --detach
# The git hooks stamp and check commit messages. Without them the first news of
# a missing trailer would be a failed check. The agent's own hooks are in the
# image already (WL-REQ-1558). Files of the project that this brings up to date
# are not the agent's work.
lode install --no-agent --no-statusline || echo "worker: the git hooks are not installed"
git reset --quiet --hard
git clean --quiet --force -d

next=
for pause in 5 15 0; do
  # It fetches the default branch when it can. Here it cannot, and the meter
  # would report every try: git gives up by itself when https is not allowed.
  next=$(GIT_ALLOW_PROTOCOL=file lode work next "$task" --json) && break
  [ "$pause" != 0 ] || die "could not enter $task"
  sleep "$pause"
done
worktree=$(python3 -c 'import json, sys; print(json.load(sys.stdin)["worktree"])' <<<"$next")
cd "$worktree"
[ "$(git branch --show-current)" = "$branch" ] || die "the server put $task on another branch than $branch"
[ -z "$stashed" ] || git stash pop --quiet

# --- the agent --------------------------------------------------------------

export WORKLODE_RESULT=$scratch/result.json
unfinished() { # says what is missing before the agent's word can be taken
  python3 "$here/result.py" "$WORKLODE_RESULT" "$scratch/checked.json" || return 0
  if grep -q '"outcome": "done"' "$scratch/checked.json" && [ -n "$(git status --porcelain)" ]; then
    echo "You reported done, but the worktree has uncommitted changes. Commit what belongs to the change and delete the rest."
  fi
}

# The sandbox is the permission boundary, so nothing asks: nobody is there to
# answer. MCP servers have nothing they could reach, and the meter refuses the
# web tools.
agent() { # agent <prompt> [more flags]
  claude --print --output-format stream-json --verbose \
    --permission-mode bypassPermissions --permission-prompts none \
    --strict-mcp-config --no-chrome --disallowedTools WebFetch,WebSearch \
    "${@:2}" <<<"$1"
}
finish="Then make sure the file named by \$WORKLODE_RESULT holds your result, as you were told."

if [ -n "${WORKLODE_TOOLS:-}" ]; then
  # The agent's program runs outside, with a login that must not get in here. It
  # works through tools.py, which the runner starts for every call with the
  # surroundings that are kept here. The file `finish` is the question whether
  # the agent has done all it must, and `problem` the answer: empty is yes.
  export WORKLODE_WORKTREE=$worktree
  (umask 077 && env -0 >"$scratch/tools.new")
  mv "$scratch/tools.new" "$scratch/tools.env"
  while :; do
    until [ -e "$scratch/finish" ]; do sleep 0.3; done
    rm -f "$scratch/finish"
    problem=$(unfinished)
    if [ -n "$problem" ]; then
      echo "worker: the agent has to finish: $problem"
      problem="$problem $finish"
    fi
    printf %s "$problem" >"$scratch/problem.new"
    mv "$scratch/problem.new" "$scratch/problem"
    [ -n "$problem" ] || break
  done
else
  agent "$prompt"
  problem=$(unfinished)
  if [ -n "$problem" ]; then
    echo "worker: asking the agent to finish: $problem"
    agent "$problem $finish" --continue
    python3 "$here/result.py" "$WORKLODE_RESULT" "$scratch/checked.json" || die "the agent left no usable result"
  fi
fi

cp "$scratch/checked.json" "$result.tmp"
sync "$result.tmp"
mv -f "$result.tmp" "$result"
echo "worker: finished, $(date -u +%FT%TZ)"
