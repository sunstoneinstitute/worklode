"""The tools of an agent whose program runs outside of its sandbox.

Such a program holds a person's login (`lode run serve --on-plan`), which must
not get in here. All that it can do to the task's work goes through this file:
the runner starts it in the sandbox once for each call, as the agent's own user.

It reads one request from standard input, a line of JSON like
{"tool": "read", "input": {"path": "go.mod"}}, and prints one answer, like
{"text": "..."} or {"error": "..."}. Standard input stays open while somebody
waits for the answer. When it ends, a command that still runs is ended too.

Besides the agent's tools there are three requests of the runner: `ready` waits
until worker.sh has entered the task, `finish` has it check the agent's result,
and `session` tells the Worklode server about the agent's session. The agent
could forge the last one, so nothing but the session's statistics rests on it.
"""

import glob
import json
import os
import select
import signal
import stat
import subprocess
import sys
import time
import urllib.error
import urllib.request

SCRATCH = os.environ.get("WORKLODE_SCRATCH", "/scratch")
COMMANDS = os.path.join(SCRATCH, "commands")

# What one answer holds at most, in characters. The agent's program cuts longer
# ones in its own way, and puts the rest in a file that the agent cannot read.
MAX_OUTPUT = 30_000
MAX_READ = 50_000
MAX_LINE = 2_000
MAX_LINES = 2_000
MAX_FOUND = 500

TIMEOUT, MAX_TIMEOUT = 900, 3600  # seconds, as worker.sh sets them for the other way


class Wrong(Exception):
    """What the agent, or the runner, is told went wrong."""


# --- the input of a call -------------------------------------------------------


def text(given, name, default=None):
    value = given.get(name, default)
    if value is None:
        raise Wrong(f'"{name}" is missing.')
    if not isinstance(value, str) or "\0" in value:
        raise Wrong(f'"{name}" is not a text.')
    return value


def number(given, name, default, least, most):
    value = given.get(name)
    if value is None:
        return default
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise Wrong(f'"{name}" is not a number.')
    return int(min(max(value, least), most))


def flag(given, name):
    value = given.get(name, False)
    if not isinstance(value, bool):
        raise Wrong(f'"{name}" is neither true nor false.')
    return value


def regular(path):
    """Refuses what is no plain file: reading a pipe would never end."""
    try:
        mode = os.stat(path).st_mode
    except OSError as e:
        raise Wrong(f"{path}: {e.strerror}.")
    if stat.S_ISDIR(mode):
        raise Wrong(f"{path} is a directory.")
    if not stat.S_ISREG(mode):
        raise Wrong(f"{path} is not a plain file.")


def cut(out, path):
    if len(out) <= MAX_OUTPUT:
        return out
    head, tail = out[: MAX_OUTPUT // 3], out[-(MAX_OUTPUT * 2 // 3) :]
    return f"{head}\n\n[Some of it is left out here. All of it is in {path}.]\n\n{tail}"


# --- commands ------------------------------------------------------------------


def nobody_waits():
    ready, _, _ = select.select([0], [], [], 0)
    return bool(ready) and os.read(0, 4096) == b""


def end(pid):
    """Ends a command and what it started, first politely."""
    for sig, patience in ((signal.SIGTERM, 3), (signal.SIGKILL, 1)):
        try:
            os.killpg(pid, sig)
        except OSError:
            return
        until = time.monotonic() + patience
        while time.monotonic() < until:
            try:
                os.waitpid(pid, os.WNOHANG)  # or it would seem to be there still
            except OSError:
                pass
            try:
                os.killpg(pid, 0)
            except OSError:
                return
            time.sleep(0.05)


def log_of(command):
    return os.path.join(COMMANDS, f"{command}.log")


def new_command():
    os.makedirs(COMMANDS, exist_ok=True)
    n = sum(name.endswith(".log") for name in os.listdir(COMMANDS))
    while True:
        n += 1
        try:
            return n, open(log_of(n), "xb")
        except FileExistsError:
            pass


def read_log(path, start=0):
    """The command's output from a position on, and where the next look begins."""
    size = os.path.getsize(path)
    most = 4 * MAX_OUTPUT  # of each end: what is left out is not even read
    with open(path, "rb") as f:
        f.seek(start)
        if size - start <= 2 * most:
            out = f.read(size - start)
        else:
            out = f.read(most)
            f.seek(size - most)
            out += f.read(most)
    return out.decode(errors="replace"), size


def run(given):
    command = text(given, "command")
    timeout = number(given, "timeout_seconds", TIMEOUT, 1, MAX_TIMEOUT)
    background = flag(given, "background")
    n, log = new_command()
    path = log_of(n)
    if background:
        done = os.path.join(COMMANDS, f"{n}.status")
        keep = 'bash -c "$1"; s=$?; echo $s >"$2.new"; mv "$2.new" "$2"'
        with log:
            child = subprocess.Popen(
                ["bash", "-c", keep, "bash", command, done],
                stdin=subprocess.DEVNULL, stdout=log, stderr=log, start_new_session=True,
            )
        with open(os.path.join(COMMANDS, f"{n}.pid"), "w") as f:
            f.write(str(child.pid))
        return f'It runs in the background as command {n}. The tool "output" shows what it prints, and stops it.'
    with log:
        child = subprocess.Popen(["bash", "-c", command], stdin=subprocess.DEVNULL, stdout=log, stderr=log, start_new_session=True)
    until, late = time.monotonic() + timeout, False
    while True:
        try:
            child.wait(0.05)
            break
        except subprocess.TimeoutExpired:
            pass
        if nobody_waits():
            end(child.pid)
            sys.exit(1)
        if time.monotonic() >= until:
            late = True
            end(child.pid)
            break
    out = cut(read_log(path)[0], path)
    if late:
        return f"{out}\n[It was ended after {timeout} seconds. Give it more time, or run it in the background.]"
    if child.returncode:
        return f"{out}\n[exit status {child.returncode}]"
    return out or "[It printed nothing.]"


def output(given):
    n = number(given, "command", 0, 0, 1 << 30)
    path, done = log_of(n), os.path.join(COMMANDS, f"{n}.status")
    stop = flag(given, "stop")
    until = time.monotonic() + number(given, "wait_seconds", 0, 0, MAX_TIMEOUT)
    try:
        with open(os.path.join(COMMANDS, f"{n}.pid")) as f:
            pid = int(f.read())
    except (OSError, ValueError):
        raise Wrong(f"No command {n} was started in the background.")
    if stop and not os.path.exists(done):
        end(pid)
        with open(done, "w") as f:
            f.write("stopped")
    while not os.path.exists(done) and time.monotonic() < until:
        if nobody_waits():
            sys.exit(1)
        time.sleep(0.1)
    state = "It still runs."
    if os.path.exists(done):
        with open(done) as f:
            state = f.read().strip()
        state = "It was stopped." if state == "stopped" else f"It has ended with exit status {state}."
    seen = os.path.join(COMMANDS, f"{n}.seen")
    try:
        with open(seen) as f:
            start = int(f.read())
    except (OSError, ValueError):
        start = 0
    out, size = read_log(path, start)
    with open(seen, "w") as f:
        f.write(str(size))
    return f"{cut(out, path) or '[Nothing new.]'}\n[{state}]"


# --- files ---------------------------------------------------------------------


def read(given):
    path = text(given, "path")
    first = number(given, "offset", 1, 1, 1 << 40)
    limit = number(given, "limit", MAX_LINES, 1, MAX_LINES)
    regular(path)
    lines, size, n, more = [], 0, 0, False
    with open(path, "rb") as f:
        if b"\0" in f.read(8192):
            raise Wrong(f"{path} is not a text file.")
        f.seek(0)
        while line := f.readline(1 << 20):
            part = line
            while part and not part.endswith(b"\n"):  # the rest of a very long line
                part = f.readline(1 << 20)
            n += 1
            if n < first:
                continue
            shown = line.decode(errors="replace").rstrip("\r\n")
            if len(shown) > MAX_LINE:
                shown = shown[:MAX_LINE] + " [the line goes on]"
            shown = f"{n}\t{shown}"
            if len(lines) == limit or size + len(shown) > MAX_READ:
                more = True
                break
            lines.append(shown)
            size += len(shown) + 1
    if not lines:
        return f"[The file has only {n} lines.]" if n else "[The file is empty.]"
    if more:
        lines.append(f"[The file goes on. Read on with offset {n}.]")
    return "\n".join(lines)


def put(path, content):
    try:
        os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
        with open(path, "w", newline="") as f:
            f.write(content)
    except OSError as e:
        raise Wrong(f"{path}: {e.strerror}.")


def write(given):
    path, content = text(given, "path"), text(given, "content")
    if os.path.exists(path):
        regular(path)
    put(path, content)
    return f"Wrote {path}."


def edit(given):
    path, old, new = text(given, "path"), text(given, "old"), text(given, "new")
    regular(path)
    try:
        with open(path, newline="") as f:
            was = f.read()
    except UnicodeDecodeError:
        raise Wrong(f"{path} is not a text file.")
    if not old or old == new:
        raise Wrong('"old" is empty, or the same as "new".')
    count = was.count(old)
    if count == 0:
        raise Wrong(f'{path} does not hold the text in "old". It must match exactly, with every space and line break.')
    if count > 1 and not flag(given, "all"):
        raise Wrong(f'{path} holds the text in "old" {count} times. Give more of what is around it, or set "all".')
    put(path, was.replace(old, new))
    return f"Changed {path} in {count} place{'s' * (count > 1)}."


def place(given):
    """The directory to look in, and the one file in it when the path names one."""
    path = os.path.realpath(text(given, "path", "."))
    if not os.path.exists(path):
        raise Wrong(f"{path} is not there.")
    return (path, None) if os.path.isdir(path) else (os.path.dirname(path), os.path.basename(path))


def in_repository(directory):
    done = subprocess.run(["git", "rev-parse", "--is-inside-work-tree"], cwd=directory, capture_output=True, text=True)
    return done.stdout.strip() == "true"


def wanted(pattern):
    return f":(glob){pattern}" if "/" in pattern else f":(glob)**/{pattern}"


def search(given):
    pattern, (directory, name) = text(given, "pattern"), place(given)
    limit = number(given, "limit", 250, 1, MAX_FOUND)
    only = text(given, "glob", "")
    args = ["git", "grep", "-n", "-I", "--no-color", "--untracked" if in_repository(directory) else "--no-index"]
    if flag(given, "ignore_case"):
        args.append("-i")
    if flag(given, "files_only"):
        args.append("-l")
    elif around := number(given, "context", 0, 0, 20):
        args.append(f"-C{around}")
    paths = [f":(literal){name}"] if name else [wanted(only)] if only else ["."]
    lines, size, said = [], 0, ""
    for kind in ("-P", "-E"):  # not every git knows the first
        child = subprocess.Popen(
            [*args, kind, "-e", pattern, "--", *paths],
            cwd=directory, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        )
        for line in child.stdout:
            shown = line.decode(errors="replace").rstrip("\r\n")[: MAX_LINE // 4]
            if len(lines) == limit or size + len(shown) > MAX_READ:
                child.kill()
                return "\n".join([*lines, "[There is more. Narrow the search down.]"])
            lines.append(shown)
            size += len(shown) + 1
        said = child.stderr.read(2000).decode(errors="replace").strip()
        if child.wait() in (0, 1):
            return "\n".join(lines) or "[Nothing found.]"
        if "Perl" not in said:
            break
    raise Wrong(f"The search failed: {said}")


def find(given):
    pattern, (directory, _) = text(given, "pattern"), place(given)
    names = set()
    if in_repository(directory):
        done = subprocess.run(
            ["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", wanted(pattern)],
            cwd=directory, capture_output=True,
        )
        if done.returncode:
            raise Wrong(f"The search failed: {done.stderr.decode(errors='replace')[:2000].strip()}")
        names.update(n for n in done.stdout.decode(errors="replace").split("\0") if n and os.path.lexists(os.path.join(directory, n)))
    else:
        for name in glob.iglob(pattern if "/" in pattern else f"**/{pattern}", root_dir=directory, recursive=True):
            names.add(name)
            if len(names) > MAX_FOUND:
                break
    lines = sorted(names)
    if len(lines) > MAX_FOUND:
        lines[MAX_FOUND:] = ["[There are more. Narrow the pattern down.]"]
    return "\n".join(lines) or "[Nothing found.]"


# --- requests of the runner ------------------------------------------------------


def wait_for(path, seconds):
    until = time.monotonic() + seconds
    while not os.path.exists(path):
        if nobody_waits():
            sys.exit(1)
        if time.monotonic() >= until:
            return False
        time.sleep(0.1)
    return True


def ready(given):
    if not wait_for(os.path.join(SCRATCH, "tools.env"), number(given, "wait_seconds", 60, 0, MAX_TIMEOUT)):
        raise Wrong("The sandbox is not ready yet.")
    enter()
    return os.getcwd()


def finish(_):
    """worker.sh answers with what is missing. When that is nothing, it ends the
    sandbox, and this answer may not get out any more."""
    problem = os.path.join(SCRATCH, "problem")
    if os.path.exists(problem):
        os.remove(problem)
    with open(os.path.join(SCRATCH, "finish"), "w"):
        pass
    if not wait_for(problem, 300):
        raise Wrong("The wrapper did not look at the result.")
    with open(problem) as f:
        return f.read()


def session(given):
    """The task's own token is in here, and nowhere else once a runner restarts."""
    over = "/end" if flag(given, "over") else ""
    request = urllib.request.Request(
        f"{os.environ['LODE_SERVER'].rstrip('/')}/api/v1/tasks/{os.environ['WORKLODE_TASK']}/agent-session{over}",
        json.dumps(given.get("report")).encode(),
        {"content-type": "application/json", "authorization": "Bearer " + os.environ["LODE_TOKEN"]},
    )
    try:
        with urllib.request.urlopen(request, timeout=30) as answer:
            answer.read()
    except urllib.error.HTTPError as e:
        raise Wrong(f"The server answered {e.code}: {e.read(500).decode(errors='replace')}")
    except OSError as e:
        raise Wrong(f"The server did not answer: {e}")
    return ""


# --------------------------------------------------------------------------------


def enter():
    """Takes over the surroundings that worker.sh made for the agent."""
    try:
        with open(os.path.join(SCRATCH, "tools.env"), "rb") as f:
            pairs = f.read().split(b"\0")
    except OSError:
        raise Wrong("The sandbox is not ready yet.")
    for pair in pairs:
        name, _, value = pair.partition(b"=")
        if name:
            os.environb[name] = value
    os.chdir(os.environ["WORKLODE_WORKTREE"])


AGENTS = {"run": run, "output": output, "read": read, "write": write, "edit": edit, "search": search, "find": find}
RUNNERS = {"ready": ready, "finish": finish, "session": session}


def main():
    # Not sys.stdin: what it reads ahead would hide the end of the input.
    line = b""
    while not line.endswith(b"\n"):
        part = os.read(0, 1 << 20)
        if not part:
            break
        line += part
    try:
        request = json.loads(line)
        tool, given = request["tool"], request.get("input") or {}
        does = AGENTS.get(tool) or RUNNERS[tool]
    except (ValueError, KeyError, TypeError, AttributeError):
        return {"error": "That is not a request."}
    try:
        if not isinstance(given, dict):
            raise Wrong("The input is not an object.")
        if tool != "ready":
            enter()
        return {"text": does(given)}
    except Wrong as e:
        return {"error": str(e)}
    except (OSError, MemoryError, KeyError) as e:
        return {"error": f"{type(e).__name__}: {e}"}


print(json.dumps(main()), flush=True)
