# The worker image of this project (WL-RULE-25, WL-REQ-27). The agents of an
# unattended run (WL-SPEC-86) work in it, one container per agent.
# scripts/worker-image.sh builds it, once for each state of its inputs
# (WL-REQ-28), and prints its name.
#
# It starts from the projects' own images because docker/base, docker/generic
# and scripts/bootstrap.sh do not exist yet. Once they do, the stages that every
# project needs belong there. The scripts it copies are in docker/worker.
#
# internal/runner/sandbox starts it without a network, with a read-only root
# file system and under a uid that has nothing to gain, so everything an agent
# needs has to be in here, come through the runner's meter, or be written to
# /scratch. It holds no credential and no GitHub client: the runner pushes.
#
# Every tool is copied out of the image that its own project publishes, so
# nothing is installed from a distribution's mirror. All of them are Debian
# trixie, which is what makes the copies fit. They are pinned by digest, so that
# the files named in worker-image.sh say all there is to say about the result.

FROM golang:1.27-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS go

# The three stages that download something. Where that goes through a proxy with
# a certificate of its own, --build-context gobuild=docker-image://<image that
# trusts it> takes their place, and nothing of it ends up in the result.
FROM go AS gobuild
FROM node:26-trixie-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS nodebuild
FROM python:3.13-slim-trixie@sha256:8ecf205d1da0963036b80808e1d91b2a92c6eb305ecf9e663b5b4934e33d0f1f AS pythonbuild

# --- what every sandbox needs: bash, git, python3, a user, the scripts ---------
#
# The docker tests of internal/runner/sandbox use this stage alone.
FROM go AS base
# A sandbox runs as 10001 or, when its runner is an ordinary user of the host,
# as that user. Postgres and others refuse a uid without a name, so the ones a
# runner is likely to have get one.
RUN for id in $(seq 100 1999) 10001; do \
      getent passwd "$id" >/dev/null || echo "agent$id:x:$id:$id::/scratch/home:/bin/bash" >>/etc/passwd; \
      getent group "$id" >/dev/null || echo "agent$id:x:$id:" >>/etc/group; \
    done; \
    install -d -m 1777 /scratch /workspace
COPY docker/worker/worker.sh docker/worker/forward.py docker/worker/result.py docker/worker/tools.py docker/worker/noprealloc.py /usr/local/lib/worklode/
# Everything that grows goes to /scratch, the one writable disk.
ENV HOME=/scratch/home GOPATH=/scratch/go PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/scratch/go/bin
WORKDIR /workspace
USER 10001:10001
ENTRYPOINT ["python3", "-I", "/usr/local/lib/worklode/noprealloc.py", "bash", "/usr/local/lib/worklode/worker.sh"]

# --- lode, and the modules this repository needs ---------------------------------
FROM gobuild AS lode
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
# jq, for agents and for the hooks in .claude/settings.json. This one is
# written in Go, so it needs no distribution package.
RUN CGO_ENABLED=0 GOBIN=/out go install -trimpath -ldflags "-s -w" github.com/itchyny/gojq/cmd/gojq@v0.12.17 && mv /out/gojq /out/jq
COPY cmd cmd
COPY docker docker
COPY internal internal
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/ \
      ./cmd/lode ./cmd/lode-hook ./cmd/lode-statusline ./cmd/lode-eventbus

# --- the agents' lifecycle hooks (WL-REQ-27, WL-REQ-1558) --------------------------
#
# `lode install` writes them for a project, and here there is none yet. So it
# installs into an empty one, and what it wrote goes to where an agent finds it
# whatever its project and its home are:
#
#   Claude Code  the settings of the whole machine. They are on the read-only
#                root, and no setting of a project can switch them off.
#   the others   a home that worker.sh copies to the sandbox's own. This image
#                has none of these agents; one built on it may.
FROM lode AS hooks
RUN set -eux; \
    git init --quiet /project; cd /project; \
    PATH=/out:$PATH HOME=/hooks/home lode install --agent all --no-statusline; \
    grep -q 'lode-hook session-start' .claude/settings.local.json; \
    mkdir /hooks/claude; \
    mv .claude/settings.local.json /hooks/claude/managed-settings.json; \
    chmod -R a+rX /hooks

# --- Node, pnpm and Claude Code ----------------------------------------------------
FROM nodebuild AS node
# Pinned: worker.sh passes flags that were checked against this version.
ARG CLAUDE_CODE_VERSION=2.1.358
# pnpm's version has one source, the web app's package.json.
COPY web/app/package.json /tmp/web/
RUN npm install --global --no-fund --no-audit \
      "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
      "$(node -p 'require("/tmp/web/package.json").packageManager')" \
    && claude --version && pnpm --version

# --- pre-commit ----------------------------------------------------------------------
#
# `lode install` chains to it where a repository uses it, and then no commit
# gets past without it. Hooks that are local to the repository work in a
# sandbox. Those that pre-commit would fetch from GitHub do not.
FROM pythonbuild AS precommit
RUN pip install --no-cache-dir --no-compile --target /out/lib/python3.13/dist-packages pre-commit==4.7.0 \
    && rm -rf /out/lib/python3.13/dist-packages/bin && mkdir /out/bin \
    && printf '#!/bin/sh\nexec python3 -m pre_commit "$@"\n' >/out/bin/pre-commit && chmod 755 /out/bin/pre-commit

# --- Postgres with pgvector, from the image CI tests against -----------------------
FROM pgvector/pgvector:pg17@sha256:5b07d56d9dff59b4dcfa6bb385f1870c9c4a2f30389bab4444e8d361e0739061 AS postgres
RUN set -eux; \
    pg=/usr/lib/postgresql/17; \
    # The JIT compiler brings all of LLVM, for nothing a test would notice.
    rm -rf "$pg"/lib/bitcode "$pg"/lib/llvmjit*; \
    mkdir -p /out/lib /out/usr/lib/postgresql /out/usr/share/postgresql /out/usr/lib/locale /out/usr/share/worklode; \
    ldd "$pg"/bin/* "$pg"/lib/*.so | awk '$3 ~ /^\// {print $3}' | sort -u | xargs -I{} cp -L {} /out/lib/; \
    cp -a "$pg" /out/usr/lib/postgresql/; \
    cp -a /usr/share/postgresql/17 /out/usr/share/postgresql/; \
    cp -a /usr/lib/locale/locale-archive /out/usr/lib/locale/; \
    # An empty cluster to copy, so that a sandbox starts in no time. Anybody may
    # connect: only the agent itself can.
    install -d -o postgres /tmp/cluster; \
    gosu postgres "$pg"/bin/initdb --pgdata=/tmp/cluster --username=postgres --auth=trust --locale=en_US.utf8 --encoding=UTF8 --no-sync; \
    cp -r /tmp/cluster /out/usr/share/worklode/postgres; \
    chmod -R a+rX /out/usr/share/worklode/postgres

# --- the worker ----------------------------------------------------------------------
FROM base AS worker
USER root
COPY --from=node /usr/local/ /usr/local/
COPY --from=precommit /out/ /usr/local/
COPY --from=lode /out/jq /out/lode /out/lode-statusline /out/lode-eventbus /usr/local/bin/
COPY --from=lode /out/lode-hook /usr/local/lib/worklode/
COPY --chmod=755 docker/worker/lode-hook.sh /usr/local/bin/lode-hook
COPY --from=hooks /hooks/claude/ /etc/claude-code/
COPY --from=hooks /hooks/home/ /usr/local/lib/worklode/home/
# A file proxy with the modules go.sum names, so that building this repository
# needs no network. What it lacks comes through the meter.
COPY --from=lode /go/pkg/mod/cache/download /usr/local/share/go-modules
ENV GOPROXY=file:///usr/local/share/go-modules,https://proxy.golang.org
COPY --chmod=755 docker/worker/services.sh /usr/local/bin/worklode-services
RUN --mount=type=bind,from=postgres,source=/out,target=/postgres set -eux; \
    cp -a /postgres/usr/. /usr/; \
    # Only the libraries this image lacks: both are the same Debian release.
    libs=/usr/lib/$(gcc -dumpmachine); \
    for lib in /postgres/lib/*; do [ -e "$libs/${lib##*/}" ] || cp "$lib" "$libs/"; done; \
    ldconfig; \
    ln -s /usr/lib/postgresql/17/bin/* /usr/local/bin/; \
    postgres --version; psql --version; lode --version; jq --version; pre-commit --version; claude --version
USER 10001:10001

# --- the worker with a stand-in for the agent, to try a night without a model ----------
FROM worker AS standin
COPY --chmod=755 docker/worker/standin.py /usr/local/lib/worklode/standin/claude
ENV PATH=/usr/local/lib/worklode/standin:$PATH

FROM worker
