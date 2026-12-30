#!/usr/bin/env python3
"""A stand-in for the agent, so that a run can be tried without a model.

It is installed under the name claude, ignores claude's flags and follows a
script instead of a model. The script is a fenced block of steps in the prompt
or, when that has none, anywhere in the task's brief (`lode task brief`):

    ```standin
    write docs/a.txt one\\ntwo\\n
    commit Add a
    result {"outcome": "done", "title": "Add a"}
    ```

A block may name the purpose it is for (```standin repair); the one that names
the current purpose wins over the one that names none. ```standin continue is
what it does when the wrapper asks it to finish properly: nothing, when there is
no such block. Without any script it writes one file, calls the model once,
commits and reports done.

Steps, one on a line:

    write <path> <text>     replace a file; \\n in text is a line break
    append <path> <text>    add to a file
    commit <message>        commit everything
    call <output tokens> [<input bytes>] [<times>]
                            ask the model for that much, and read the answer
    sh <command>            run it; the script goes on if it fails
    sleep <seconds>
    hang                    do nothing, for ever
    crash [<status>]        stop here; without a status, by SIGKILL
    result <json>           write the result file as given
"""

import json
import os
import re
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request

TASK = os.environ.get("WORKLODE_TASK", "task")
PURPOSE = "continue" if "--continue" in sys.argv else os.environ.get("WORKLODE_PURPOSE", "build")
DEFAULT = f"""\
append standin/{TASK}.txt {PURPOSE}\\n
call 1000 2000
commit Work on {TASK}
result {{"outcome": "done", "title": "Work on {TASK}", "body": "Made by the stand-in agent."}}
"""
BLOCK = re.compile(r"^[ \t]*```standin[ \t]*(\w*)[ \t]*\n(.*?)^[ \t]*```[ \t]*$", re.M | re.S)


def say(**event):
    print(json.dumps(event), flush=True)


def strings(value):
    if isinstance(value, str):
        yield value
    elif isinstance(value, (list, dict)):
        for v in value.values() if isinstance(value, dict) else value:
            yield from strings(v)


def pick(texts):
    blocks = {}
    for text in texts:
        for purpose, steps in BLOCK.findall(text):
            blocks.setdefault(purpose, steps)
    return blocks.get(PURPOSE, blocks.get("") if PURPOSE != "continue" else None)


def script(prompt):
    # Like claude, --continue goes on with the conversation of the first launch.
    said = os.path.expanduser("~/.standin")
    if PURPOSE == "continue":
        with open(said) as f:
            prompt = f.read()
    else:
        with open(said, "w") as f:
            f.write(prompt)
    found = pick([prompt])
    if found is None:
        brief = subprocess.run(["lode", "task", "brief", TASK, "--json"], capture_output=True, text=True)
        if brief.returncode == 0:
            found = pick(strings(json.loads(brief.stdout)))
    if found is None:
        return "" if PURPOSE == "continue" else DEFAULT
    return found


def call(tokens, size=0):
    """One request as claude makes it, streamed. Refused means the end, as for claude."""
    request = urllib.request.Request(
        os.environ["ANTHROPIC_BASE_URL"] + "/v1/messages",
        json.dumps({
            "model": os.environ.get("ANTHROPIC_MODEL", "stand-in"),
            "max_tokens": tokens,
            "stream": True,
            "messages": [{"role": "user", "content": "x" * max(size, 1)}],
        }).encode(),
        {
            "content-type": "application/json",
            "anthropic-version": "2023-06-01",
            "authorization": "Bearer " + os.environ.get("ANTHROPIC_AUTH_TOKEN", ""),
        },
    )
    for attempt in range(10):
        try:
            with urllib.request.urlopen(request, timeout=600) as answer:
                say(type="call", bytes=len(answer.read()))
                return
        except urllib.error.HTTPError as e:
            say(type="refused", status=e.code, body=e.read(2000).decode(errors="replace"))
            if e.code < 500 and e.code != 429:
                sys.exit(1)
        except OSError as e:
            say(type="unreachable", error=str(e))
        time.sleep(min(2**attempt, 30))
    sys.exit(1)


def put(path, text, mode):
    if os.path.dirname(path):
        os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, mode) as f:
        f.write(text.replace("\\n", "\n"))


def step(line):
    verb, _, rest = line.partition(" ")
    if verb in ("write", "append"):
        path, _, text = rest.partition(" ")
        put(path, text, "w" if verb == "write" else "a")
    elif verb == "commit":
        subprocess.run(["git", "add", "--all"], check=True)
        subprocess.run(["git", "commit", "--quiet", "--message", rest], check=True)
    elif verb == "call":
        tokens, size, times = (rest + " 0 1" if " " not in rest else rest + " 1").split()[:3]
        for _ in range(int(times)):
            call(int(tokens), int(size))
    elif verb == "sh":
        done = subprocess.run(["bash", "-c", rest], stderr=subprocess.STDOUT, stdout=subprocess.PIPE, text=True, errors="replace")
        say(type="sh", status=done.returncode, output=done.stdout[-20000:])
    elif verb == "sleep":
        time.sleep(float(rest))
    elif verb == "hang":
        while True:
            time.sleep(3600)
    elif verb == "crash":
        if rest:
            sys.exit(int(rest))
        os.kill(os.getpid(), signal.SIGKILL)
    elif verb == "result":
        with open(os.environ["WORKLODE_RESULT"], "w") as f:
            f.write(rest)
    else:
        sys.exit(f"standin: unknown step: {line}")


for line in script(sys.stdin.read()).splitlines():
    line = line.strip()
    if line:
        say(type="step", purpose=PURPOSE, step=line[:500])
        step(line)
