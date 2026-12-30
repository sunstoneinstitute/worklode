#!/usr/bin/env bash
# Print how many bytes of disk a sandbox takes:
#
#   measure.sh <directory>...
#
# It runs in a container of its own: as root, so that no mode of a directory
# hides anything and no signal of the agent's reaches it, with the sandbox's
# directories mounted read-only and in the sandbox's process namespace. It looks
# at names, sizes and links only, and runs nothing but what its image holds.
set -euo pipefail
export LC_ALL=C

# Without this nothing would show the files that only a process holds.
ls /proc/1/task/1/fd >/dev/null

# Files vanish while du walks, which it reports as a failure. The total on its
# last line is good all the same.
total=$(du --summarize --total --block-size=1 -- "$@" 2>/dev/null | tail --lines=1) || true
[[ $total =~ ^([0-9]+)$'\t'total$ ]]
total=${BASH_REMATCH[1]}

# A deleted file takes its space until nobody has it open, mapped or running.
# Every thread is asked: it may have descriptors of its own, and a process whose
# first thread has gone shows its memory only under another one's number. Files
# in memory are not on these disks. One that is deleted after du saw it counts
# twice; asking in the other order would miss it.
#
# find says 1 when something vanished meanwhile. Anything else means that it did
# not get to the end, so there is no total.
disks=$(stat --format=%d -- "$@" | tr "\n" " ")
cd /proc
threads=([0-9]*/task/[0-9]*)
{
  printf '%s/fd\0' "${threads[@]}"
  printf '%s/map_files\0' "${threads[@]##*/}"
  printf '%s/exe\0' "${threads[@]##*/}"
} |
  { find -L -files0-from - -maxdepth 1 -type f -links 0 -printf '%D %i %b\n' 2>/dev/null || (($? == 1)); } |
  awk -v disks="$disks" -v total="$total" '
    BEGIN { n = split(disks, d, " "); for (i = 1; i <= n; i++) ours[d[i]] = 1 }
    ($1 in ours) && !(($1, $2) in seen) { seen[$1, $2] = 1; total += $3 * 512 }
    END { printf "%.0f\n", total }'
