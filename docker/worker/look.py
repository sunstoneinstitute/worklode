"""Say what the runner wants to know of a workspace that it does not see itself:

    look.py <workspace> <how much of the log's end>

It prints one JSON object: `active` is when something in the workspace last
changed, in seconds, `result` what the wrapper wrote last (missing when there is
nothing to be read) and `log` the end of the agent's log.

It runs in a container of its own with the workspace mounted read-only, and only
there: the agent has written all of it, and may still do so. So it follows no
link and waits for no pipe. internal/runner/sandbox/workspace.go does the same
for a workspace that the runner has on its own disk.
"""

import json
import os
import stat
import sys

MAX_RESULT = 1 << 20
MAX_ENTRIES = 300_000


def end(top, name, limit, whole):
    """The last bytes of a plain file, or None. whole wants nothing of a longer one."""
    folder = fd = -1
    try:
        folder = os.open(os.path.join(top, ".git"), os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=folder)
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or whole and info.st_size > limit:
            return None
        os.lseek(fd, max(0, info.st_size - limit), os.SEEK_SET)
        data = b""
        while len(data) < limit and (more := os.read(fd, limit - len(data))):
            data += more
        return data.decode("utf-8", "replace")
    except OSError:
        return None
    finally:
        for f in (fd, folder):
            if f >= 0:
                os.close(f)


def active(top):
    """When anything last changed. Installed packages are many, and nobody works in them."""
    latest, seen, folders = 0.0, 0, [top]
    while folders:
        try:
            with os.scandir(folders.pop()) as entries:
                for entry in entries:
                    seen += 1
                    if seen > MAX_ENTRIES:
                        return latest
                    try:
                        latest = max(latest, entry.stat(follow_symlinks=False).st_mtime)
                        if entry.is_dir(follow_symlinks=False) and entry.name != "node_modules":
                            folders.append(entry.path)
                    except OSError:
                        pass  # it has just gone
        except OSError:
            pass
    return latest


found = {"active": active(sys.argv[1])}
result = end(sys.argv[1], ".worklode-result", MAX_RESULT, True)
if result is not None:
    found["result"] = result
if limit := int(sys.argv[2]):
    found["log"] = end(sys.argv[1], "worklode-agent.log", limit, False) or ""
json.dump(found, sys.stdout)
