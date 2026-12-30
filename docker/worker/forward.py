"""Forward a port on 127.0.0.1 to a unix socket: forward.py <socket> <port file>.

A sandbox has no network, so programs in it that only speak TCP reach the
runner's meter through this. The port is any free one; its number is written to
the port file once connections are accepted.
"""

import os
import socket
import sys
import threading
import time

# The runner may be restarting, and its meter with it.
PATIENCE = 60

# After that, the answer a busy provider gives. It is the one Claude Code waits
# out for as long as it takes (CLAUDE_CODE_RETRY_WATCHDOG); a 503 it gives up on.
NOBODY = b"HTTP/1.1 529 Overloaded\r\nRetry-After: 30\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"


def connect(path):
    deadline = time.monotonic() + PATIENCE
    while True:
        upstream = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            upstream.connect(path)
            return upstream
        except OSError:
            upstream.close()
            if time.monotonic() > deadline:
                raise
            time.sleep(0.5)


def pump(source, target):
    try:
        while data := source.recv(65536):
            target.sendall(data)
    except OSError:
        pass
    finally:
        try:
            target.shutdown(socket.SHUT_WR)
        except OSError:
            pass


def serve(client, path):
    with client:
        try:
            upstream = connect(path)
        except OSError:
            try:
                client.sendall(NOBODY)
            except OSError:
                pass
            return
        with upstream:
            back = threading.Thread(target=pump, args=(upstream, client), daemon=True)
            back.start()
            pump(client, upstream)
            back.join()


def main():
    path, port_file = sys.argv[1:]
    listener = socket.create_server(("127.0.0.1", 0), backlog=128)
    with open(port_file + ".tmp", "w") as f:
        f.write(str(listener.getsockname()[1]))
    os.replace(port_file + ".tmp", port_file)
    while True:
        client, _ = listener.accept()
        threading.Thread(target=serve, args=(client, path), daemon=True).start()


main()
