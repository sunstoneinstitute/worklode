#!/bin/bash
# lode-hook as the agents of the worker image see it.
#
# An agent waits for its lifecycle hooks, for up to ten minutes each, and reads
# exit status 2 of some as a request to go on working, which costs money. So they
# get half a minute here, and any failure of theirs is a plain 1. lode-hook has
# shorter limits of its own; this is for the day they do not hold.
#
# The limit is not in the agent's settings because those have to stay as
# `lode install` writes them: Claude Code runs a hook once when a project binds
# the same one, and twice when the two differ in anything.
#
# Git's hooks go straight through. They may run a project's own checks, which
# take their time, and their exit status decides about a commit.
hook=/usr/local/lib/worklode/lode-hook
case "${1:-}" in
session-start | subagent-start | session-end | heartbeat | worktree-enter)
  timeout --kill-after=2 30 "$hook" "$@" || exit 1
  ;;
*) exec "$hook" "$@" ;;
esac
