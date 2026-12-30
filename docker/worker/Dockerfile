# The image an unattended run's agents work in (WL-SPEC-86), one container per
# agent. Build it from the repository root:
#
#   docker build -f docker/worker/Dockerfile -t worklode-worker .
#
# internal/runner/sandbox starts it without a network, with a read-only root
# file system and under a uid that has nothing to gain, so everything an agent
# needs has to be in here, come through the runner's meter, or be written to
# /scratch. It holds no credential and no GitHub client: the runner pushes.
#
# Every tool is copied out of the image that its own project publishes, so
# nothing is installed from a distribution's mirror and one tag here is one
# version. All of them are Debian trixie, which is what makes the copies fit.

ARG GO_IMAGE=golang:1.27-trixie
ARG NODE_IMAGE=node:26-trixie-slim
# The stages that download through a company proxy need its certificate. Pass
# images that trust it; neither ends up in the result.
ARG GO_BUILD_IMAGE=${GO_IMAGE}
ARG NODE_BUILD_IMAGE=${NODE_IMAGE}

# --- what every sandbox needs: bash, git, python3, a user, the scripts ---------
#
# The docker tests of internal/runner/sandbox build on this stage alone.
FROM ${GO_IMAGE} AS base
# A sandbox runs as the uid of the runner that owns the workspace, or as 1000
# when that is root. Postgres and others refuse a uid without a name, so the
# ones a runner is likely to have get one.
RUN for uid in $(seq 1000 1999); do \
      echo "agent$uid:x:$uid:$uid::/scratch/home:/bin/bash" >>/etc/passwd; \
      echo "agent$uid:x:$uid:" >>/etc/group; \
    done; \
    install -d -m 1777 /scratch /workspace
COPY docker/worker/worker.sh docker/worker/forward.py docker/worker/result.py /usr/local/lib/worklode/
# Everything that grows goes to /scratch, the one writable disk.
ENV HOME=/scratch/home GOPATH=/scratch/go PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/scratch/go/bin
WORKDIR /workspace
USER 1000:1000
ENTRYPOINT ["bash", "/usr/local/lib/worklode/worker.sh"]

# --- lode, and the modules this repository needs ---------------------------------
FROM ${GO_BUILD_IMAGE} AS lode
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
# jq, for agents and for the hooks in .claude/settings.json. This one is
# written in Go, so it needs no distribution package.
RUN CGO_ENABLED=0 GOBIN=/out go install -trimpath -ldflags "-s -w" github.com/itchyny/gojq/cmd/gojq@v0.12.17 && mv /out/gojq /out/jq
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/ \
      ./cmd/lode ./cmd/lode-hook ./cmd/lode-statusline ./cmd/lode-eventbus

# --- Node, pnpm and Claude Code ----------------------------------------------------
FROM ${NODE_BUILD_IMAGE} AS node
# Pinned: worker.sh passes flags that were checked against this version.
ARG CLAUDE_CODE_VERSION=2.1.358
# pnpm's version has one source, the web app's package.json.
COPY web/app/package.json /tmp/web/
RUN npm install --global --no-fund --no-audit \
      "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
      "$(node -p 'require("/tmp/web/package.json").packageManager')" \
    && claude --version && pnpm --version

# --- Postgres with pgvector, from the image CI tests against -----------------------
FROM pgvector/pgvector:pg17 AS postgres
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
COPY --from=lode /out/ /usr/local/bin/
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
    postgres --version; psql --version; lode --version; jq --version; claude --version
USER 1000:1000

# --- the worker with a stand-in for the agent, to try a night without a model ----------
FROM worker AS standin
COPY --chmod=755 docker/worker/standin.py /usr/local/lib/worklode/standin/claude
ENV PATH=/usr/local/lib/worklode/standin:$PATH

FROM worker
