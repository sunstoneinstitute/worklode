#!/usr/bin/env python3
"""A stand-in for Claude Code on the runner's machine, for tests without a login
and without a model.

It speaks what internal/runner/plan uses of Claude Code: `auth status`, and
--print with JSON lines both ways. It starts the MCP server that it is given and
works through that alone, so a script of the task runs where an agent's work
would. The script is the one of docker/worker/standin.py: a fenced block
```standin in the prompt or in the task's brief, one step a line, or one like
```standin rebase for a launch with that purpose. Every step is
an answer of the model with 100 tokens in and 10 out, and `call <out> [<bytes in>]
[<times>]` one that is as long as it says.

    write, append, commit, sh, result    as there, each through a tool
    sleep, hang                          between two answers
    crash                                kills this program, once
    broken <bytes> [hang|sealed]         an answer that breaks off after so much
                                         text and input of a tool, with as many
                                         tokens of thinking that it does not show.
                                         Then it hangs, or asks again. Sealed, all
                                         that comes is a signature of thinking and
                                         a redacted block, so long each

What it says of the account comes from claude.json beside it, if there is one:

    account   what it says of its login, in place of the truth
    status    the same for `auth status`
    limit     members of rate_limit_info
    limit_asked  the same in place of limit, for a start without tools
    silent    true: not a word about the plan
    silent_asked  false: but not for a start without tools
    slow_asked  true: a start without tools waits with its answer until it is not
    reject    {"after": <answers>, "until": <unix time>}: the plan's limit is
              reached after so many answers of all starts, until then
    fail      {"times": n, "status": 529, "word": "overloaded"}: so many answers fail
    tools     more tools than it was given
    mute      true: answers come without their use
    sent      settings that an organization sends with a token. Without any, an
              empty object is written down, as the program does
    init      false: no line that says which tools it has

It writes each start to starts.jsonl beside it, with its arguments, its
environment and its directory.
"""

import json
import os
import re
import signal
import subprocess
import sys
import time
import uuid

HERE = os.path.dirname(os.path.realpath(__file__))
CONFIG = os.environ.get("CLAUDE_CONFIG_DIR", "")
TOKEN = os.environ.get("CLAUDE_CODE_OAUTH_TOKEN", "")
BLOCK = re.compile(r"^[ \t]*```standin[ \t]*(\w*)[ \t]*\n(.*?)^[ \t]*```[ \t]*$", re.M | re.S)
STRICT = {
    "--print": None, "--input-format": "stream-json", "--output-format": "stream-json", "--verbose": None,
    "--include-partial-messages": None, "--tools": "", "--restricted": None, "--setting-sources": "",
    "--disable-slash-commands": None, "--no-chrome": None, "--strict-mcp-config": None,
    "--permission-mode": "dontAsk", "--allowedTools": "mcp__task",
}


EMAIL = "owner@made-up.example"
FINISH = "the file named by $WORKLODE_RESULT holds your result"

DEFAULT = [
    'sh mkdir -p standin && echo "$WORKLODE_PURPOSE" >>"standin/$WORKLODE_TASK.txt"',
    "call 1000 2000",
    "commit Work on the task",
    'result {"outcome": "done", "title": "Work on the task", "body": "Made by the stand-in agent."}',
]


def strings(value):
    if isinstance(value, str):
        yield value
    elif isinstance(value, (list, dict)):
        for v in value.values() if isinstance(value, dict) else value:
            yield from strings(v)


def setting(name, default):
    try:
        with open(os.path.join(HERE, "claude.json")) as f:
            return json.load(f).get(name, default)
    except FileNotFoundError:
        return default


def counter(name, add=0):
    path = os.path.join(HERE, name)
    try:
        with open(path) as f:
            n = int(f.read() or 0)
    except FileNotFoundError:
        n = 0
    if add:
        with open(path, "w") as f:
            f.write(str(n + add))
    return n + add


def status():
    signed = os.path.exists(os.path.join(CONFIG, ".credentials.json"))
    said = {"loggedIn": bool(TOKEN) or signed, "authMethod": "oauth_token" if TOKEN else "claude.ai" if signed else "none", "apiProvider": "firstParty", "configDirectory": CONFIG}
    if signed and not TOKEN:
        said.update(subscriptionType="max", email=EMAIL)
    said.update(setting("status", {}))
    print(json.dumps(said, indent=2))
    sys.exit(0 if said["loggedIn"] else 1)


def conversation(session):
    """Where it is kept, by the directory that the program works in."""
    return os.path.join(CONFIG, "projects", re.sub(r"[^a-zA-Z0-9]", "-", os.getcwd()), session + ".jsonl")


def option(name):
    return sys.argv[sys.argv.index(name) + 1] if name in sys.argv else None


def emit(**event):
    print(json.dumps(event), flush=True)


class Server:
    """The one MCP server, as --mcp-config names it."""

    def __init__(self, config):
        self.n, self.child, self.tools = 0, None, []
        servers = json.load(open(config))["mcpServers"]
        for self.name, s in servers.items():
            self.child = subprocess.Popen([s["command"], *s["args"]], env=s["env"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
            self.ask("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "stand-in", "version": "1"}})
            self.send({"jsonrpc": "2.0", "method": "notifications/initialized"})
            self.tools = [f"mcp__{self.name}__{t['name']}" for t in self.ask("tools/list", {})["tools"]]

    def send(self, message):
        self.child.stdin.write(json.dumps(message) + "\n")
        self.child.stdin.flush()

    def ask(self, method, params):
        self.n += 1
        self.send({"jsonrpc": "2.0", "id": self.n, "method": method, "params": params})
        for line in self.child.stdout:
            answer = json.loads(line)
            if answer.get("id") == self.n:
                if "error" in answer:
                    sys.exit(f"stand-in: {answer['error']}")
                return answer["result"]
        sys.exit("stand-in: the MCP server is gone")


class Talk:
    def __init__(self):
        self.model, self.server = option("--model"), Server(option("--mcp-config"))
        self.id = option("--resume") or str(uuid.uuid4())
        self.file = conversation(self.id)
        if TOKEN:  # it does not ask with a person's own login
            with open(os.path.join(CONFIG, "remote-settings.json"), "w") as f:
                json.dump(setting("sent", {}), f, indent=2)
        self.kept = {"prompt": "", "steps": None, "done": 0, "input": 0, "output": 0, "crashed": 0}
        if option("--resume"):
            with open(self.file) as f:
                self.kept = json.load(f)
        self.budget = float(option("--max-budget-usd"))

    def keep(self):
        os.makedirs(os.path.dirname(self.file), exist_ok=True)
        with open(self.file + ".new", "w") as f:
            json.dump(self.kept, f)
        os.replace(self.file + ".new", self.file)

    def end(self, **more):
        result = {"type": "result", "subtype": "success", "is_error": False, "result": "", "session_id": self.id, "total_cost_usd": 0.0}
        if not setting("mute", False):
            result["modelUsage"] = {self.model: {"inputTokens": self.kept["input"], "outputTokens": self.kept["output"], "cacheReadInputTokens": 0, "cacheCreationInputTokens": 0}}
        emit(**{**result, **more})

    def limit(self, **more):
        info = {"status": "allowed", "rateLimitType": "five_hour", "resetsAt": int(time.time()) + 7200, "overageStatus": "rejected",
                "overageDisabledReason": "org_level_disabled", "isUsingOverage": False, "unifiedWindows": {"five_hour": {"utilization": 0.4}}}
        given = setting("limit", {})
        info.update(given if self.server.child else setting("limit_asked", given))
        info.update(more)
        if not (setting("silent", False) and (self.server.child or setting("silent_asked", True))):
            emit(type="rate_limit_event", rate_limit_info={k: v for k, v in info.items() if v is not None})

    def answer(self, tokens_in=100, tokens_out=10, text=None, call=None):
        """One answer of the model. False means that there is none, and the end."""
        fail = setting("fail", {})
        if counter("failed") < fail.get("times", 0):
            counter("failed", 1)
            emit(type="assistant", error=fail["word"], message={"role": "assistant", "content": [{"type": "text", "text": "API Error"}]})
            self.end(is_error=True, api_error_status=fail["status"], result=f"API Error: {fail['status']}")
            return False
        reject = setting("reject", {})
        if reject and counter("answers") >= reject["after"] and time.time() < reject["until"]:
            self.limit(status="rejected", resetsAt=reject["until"])
            emit(type="assistant", error="rate_limit", message={"role": "assistant", "content": [{"type": "text", "text": "You've hit your limit"}]})
            self.end(is_error=True, api_error_status=429, result="You've hit your limit")
            return False
        counter("answers", 1)
        usage = {} if setting("mute", False) else {"input_tokens": tokens_in, "output_tokens": 1, "service_tier": "standard"}
        emit(type="stream_event", event={"type": "message_start", "message": {"id": "msg_1", "model": self.model, "usage": usage}}, session_id=self.id)
        content = [{"type": "text", "text": text}] if text else []
        if call:
            content.append({"type": "tool_use", "id": "toolu_1", "name": f"mcp__task__{call[0]}", "input": call[1]})
        emit(type="assistant", message={"role": "assistant", "content": content}, session_id=self.id)
        usage = {} if setting("mute", False) else {"output_tokens": tokens_out}
        emit(type="stream_event", event={"type": "message_delta", "delta": {}, "usage": usage}, session_id=self.id)
        emit(type="stream_event", event={"type": "message_stop"}, session_id=self.id)
        self.limit()
        self.kept["input"] += tokens_in
        self.kept["output"] += tokens_out
        self.keep()
        return True

    def broken(self, size, how):
        counter("answers", 1)
        emit(type="stream_event", event={"type": "message_start", "message": {"id": "msg_1", "model": self.model, "usage": {"input_tokens": 100, "output_tokens": 1}}}, session_id=self.id)
        sealed = how == "sealed"
        if sealed:
            emit(type="stream_event", event={"type": "content_block_start", "index": 0, "content_block": {"type": "redacted_thinking", "data": "x" * size}}, session_id=self.id)
        else:
            emit(type="system", subtype="thinking_tokens", estimated_tokens=size, estimated_tokens_delta=size)
        for delta in ({"type": "signature_delta", "signature": "x" * size},) if sealed else ({"type": "thinking_delta", "thinking": "hmm"}, {"type": "text_delta", "text": "x" * size}, {"type": "input_json_delta", "partial_json": "x" * size}):
            emit(type="stream_event", event={"type": "content_block_delta", "index": 0, "delta": delta}, session_id=self.id)
        while how == "hang":
            time.sleep(3600)
        emit(type="stream_event", event={"type": "message_stop"}, session_id=self.id)
        emit(type="user", message={"role": "user", "content": [{"type": "text", "text": "Your response above was cut off mid-stream."}]})
        self.kept["input"] += 100
        self.kept["output"] += 1

    def tool(self, name, given):
        got = self.server.ask("tools/call", {"name": name, "arguments": given})
        text = "".join(c.get("text", "") for c in got["content"])
        emit(type="user", message={"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "is_error": got.get("isError", False), "content": text}]})
        return text

    def script(self, said):
        """The steps for a message."""
        purpose, texts = "", [said]
        if FINISH in said:
            purpose, texts = "continue", [self.kept["prompt"]]
        elif not BLOCK.search(said):
            try:
                texts = list(strings(json.loads(self.tool("run", {"command": 'lode task brief "$WORKLODE_TASK" --json'}))))
            except ValueError:
                texts = []
        kinds = [purpose]
        if not purpose:  # the sandbox knows what kind of launch this is
            kinds.insert(0, self.tool("run", {"command": 'echo "$WORKLODE_PURPOSE"'}).strip())
        for text in texts:
            blocks = dict(reversed(BLOCK.findall(text)))
            for kind in kinds:
                if kind in blocks:
                    return [line.strip() for line in blocks[kind].splitlines() if line.strip()]
        return [] if purpose else DEFAULT

    def step(self, line):
        verb, _, rest = line.partition(" ")
        call = None
        if verb == "write":
            path, _, text = rest.partition(" ")
            call = ("write", {"path": path, "content": text.replace("\\n", "\n")})
        elif verb == "append":
            path, _, text = rest.partition(" ")
            text = text.replace("\\n", "\n").replace("'", "'\\''")
            call = ("run", {"command": f"mkdir -p \"$(dirname '{path}')\" && printf %s '{text}' >>'{path}'"})
        elif verb == "commit":
            call = ("run", {"command": "git add --all && git commit --quiet --message '" + rest.replace("'", "'\\''") + "'"})
        elif verb == "sh":
            call = ("run", {"command": rest})
        elif verb == "result":
            call = ("run", {"command": "printf %s '" + rest.replace("'", "'\\''") + "' >\"$WORKLODE_RESULT\""})
        elif verb == "call":
            out, size, times = ([*rest.split(), "0", "1"] if " " not in rest else [*rest.split(), "1"])[:3]
            for _ in range(int(times)):
                if not self.answer(max(int(size) // 4, 1), int(out), "I think."):
                    return False
            return True
        elif verb == "sleep":
            time.sleep(float(rest))
            return True
        elif verb == "broken":
            size, _, how = rest.partition(" ")
            self.broken(int(size), how)
            return self.answer(text="Where was I?")
        elif verb == "hang":
            while True:
                time.sleep(3600)
        elif verb == "crash":
            if not self.kept["crashed"]:
                self.kept["crashed"] = 1
                self.keep()
                os.killpg(0, signal.SIGKILL)
            return True
        else:
            sys.exit(f"stand-in: unknown step: {line}")
        if not self.answer(text=line[:200], call=call):
            return False
        self.tool(*call)
        return True

    def introduce(self):
        emit(type="system", subtype="init", session_id=self.id, claude_code_version="0.0.0", model=self.model,
             tools=self.server.tools + setting("tools", []), slash_commands=[], skills=[],
             mcp_servers=[{"name": self.server.name, "status": "connected"}] if self.server.child else [])

    def hear(self, said):
        if setting("init", True):
            self.introduce()
        while not self.server.child and setting("slow_asked", False):
            time.sleep(0.02)
        if not self.server.child:
            return self.answer(text="ready") and self.end()
        if self.kept["steps"] is None or FINISH in said:
            if not self.answer(text="I look at the task."):
                return None
            self.kept["prompt"] = self.kept["prompt"] or said
            self.kept.update(steps=self.script(said), done=0)
            self.keep()
        while self.kept["done"] < len(self.kept["steps"]):
            if not self.step(self.kept["steps"][self.kept["done"]]):
                return None
            self.kept["done"] += 1
            self.keep()
        return self.answer(text="I am done.") and self.end()


def main():
    if sys.argv[1:] == ["auth", "status"]:
        status()
    with open(os.path.join(HERE, "starts.jsonl"), "a") as f:
        f.write(json.dumps({"args": sys.argv[1:], "env": dict(os.environ), "dir": os.getcwd(), "in_it": os.listdir()}) + "\n")
    for name, value in STRICT.items():
        if name not in sys.argv or value is not None and option(name) != value:
            sys.exit(f"stand-in: {name} is missing or wrong")
    session = option("--resume")
    if session and not os.path.exists(conversation(session)):
        emit(type="result", subtype="error_during_execution", is_error=True, session_id=session, usage={"input_tokens": 0}, modelUsage={})
        sys.exit(f"No conversation found with session ID: {session}")
    talk = None
    for line in sys.stdin:
        message = json.loads(line)
        if message["type"] == "control_request":
            account = {"apiProvider": "firstParty", **({"tokenSource": "CLAUDE_CODE_OAUTH_TOKEN"} if TOKEN else {"subscriptionType": "Claude Max", "email": EMAIL})}
            emit(type="control_response", response={"subtype": "success", "request_id": message["request_id"], "response": {"account": setting("account", account)}})
        elif message["type"] == "user":
            talk = talk or Talk()
            talk.hear(message["message"]["content"])


main()
