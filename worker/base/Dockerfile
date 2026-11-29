# eriphe-base: what every task container starts from. The agent is not in
# it: eriphe-device injects it at /opt/eriphe/bin (worker/agents/), and the
# agent installs what else it needs (apt, uv, npm), as root in its
# disposable container, through the device's egress relay.
FROM ghcr.io/astral-sh/uv:0.13.6 AS uv

# Debian trixie with Node.js 24 and npm.
FROM node:24-trixie-slim

# Python 3 (the system's, for scripts and apt's own tools); uv brings any
# other version. No git, gh or compilers: the agent installs them when a task
# needs them, and the device's cache keeps the packages.
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl python3 \
    && rm -rf /var/lib/apt/lists/* /var/cache/apt/*.bin \
    && npm uninstall -g corepack && rm -rf /opt/yarn-* /usr/local/bin/yarn /usr/local/bin/yarnpkg
COPY --from=uv /uv /uvx /usr/local/bin/

# eriphe-file: a task's files as nodes of the graph (put, get), streamed
# through the device. eriphe-capture: a web page as an image, given with
# eriphe-file. Scripts only: the headless browser eriphe-capture drives
# (Debian's chromium-headless-shell, about 290 MB unpacked) is installed on
# first use, through apt and /cache, for the tasks that capture a page.
COPY --chmod=755 eriphe-file eriphe-capture /usr/local/bin/

# eriphe-browser: the browser tool of a task (an MCP server over stdio, see
# the script). Playwright MCP is baked in, pinned (about 19 MB, no browser:
# PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD); the browser is Debian's, installed on
# first use by eriphe-chromium as for eriphe-capture. Checked here: it
# answers MCP's initialize and lists its tools (no browser is needed for
# that).
ARG PLAYWRIGHT_MCP=0.0.86
RUN PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm install -g --no-fund --no-audit @playwright/mcp@${PLAYWRIGHT_MCP} \
    && npm cache clean --force
COPY --chmod=755 eriphe-browser eriphe-chromium /usr/local/bin/
RUN (printf '%s\n' \
      '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"build","version":"0"}}}' \
      '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
      '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'; sleep 10) \
    | timeout 30 eriphe-browser | grep -q -m1 '"browser_navigate"'

# apt for a task: as root without capabilities (no sandbox user to switch
# to), its downloads and lists in /cache, kept for the next task. The Debian
# image's docker-clean would delete them after each install.
COPY apt.conf /etc/apt/apt.conf.d/90eriphe
RUN rm -f /etc/apt/apt.conf.d/docker-clean

# The node image's UID 1000 user, renamed: a non-root user for whoever wants
# one (tasks run as root, see device/README.md).
RUN usermod -l eriphe -d /home/eriphe -m node && groupmod -n eriphe node \
    && mkdir -p /work /cache

# The agent eriphe-device injects, and its helpers, come first in PATH.
# Package caches go to /cache, a volume the device keeps between tasks.
ENV PATH=/opt/eriphe/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    LANG=C.UTF-8 \
    DEBIAN_FRONTEND=noninteractive \
    DISABLE_AUTOUPDATER=1 \
    OPENCODE_DISABLE_AUTOUPDATE=1 \
    npm_config_cache=/cache/npm \
    PIP_CACHE_DIR=/cache/pip \
    UV_CACHE_DIR=/cache/uv \
    UV_PYTHON_INSTALL_DIR=/cache/uv/python \
    UV_LINK_MODE=copy \
    GOMODCACHE=/cache/go/mod \
    GOCACHE=/cache/go/build \
    XDG_CACHE_HOME=/cache/xdg

# The agents eriphe-device can inject in this image (device/inject.go); acp is
# any other ACP agent, by its command.
LABEL eriphe.runtimes="claude-code,opencode,codex,vibe,acp"

WORKDIR /work

# eriphe-core tells when a machine is behind by it (core/updates.go).
ARG VERSION=dev
LABEL org.opencontainers.image.version=$VERSION
