# The default image agent containers run in: PHP 8.4 with bcmath, gd, intl,
# pdo_mysql and zip and no memory_limit on the command line (as setup-php and
# most developer machines run it), Composer, Node 22, git, procps (kill, ps,
# pkill) and a headless Chromium, without agent CLIs, which come from the
# tools volume (plan M4). A project that needs another toolchain uses the
# docker environment with its own image (decision
# 2026-11-16-project-toolchains). Every machine's runner builds it from this
# file and it is published nowhere (decision 2026-12-27-off-github). Runs as
# uid 1000, the user the workspace's git runs as, which Claude Code also
# requires for --dangerously-skip-permissions.
#
# So that every machine builds the same, each image below is named by its
# version and digest, and nothing is installed by a script from the network;
# a test refuses both. Only Debian's packages (git, procps, Chromium, ...) may
# differ, by the day of the build. To move a version forward:
#   1. pick the image's new tag on Docker Hub (php:8.4.<n>-cli-bookworm,
#      node:22.<n>.<n>-bookworm-slim, composer:2.<n>.<n>,
#      mlocati/php-extension-installer:<n>.<n>.<n>);
#   2. run: docker buildx imagetools inspect <image>:<tag>
#      and check that it lists linux/amd64 and linux/arm64;
#   3. put the tag and the "Digest:" at the top of its output (the list's, not
#      one platform's) in the line below. Docker goes by the digest only, so
#      always change the two together.
# A changed file is a new image: every runner builds it after its next update.
#
# Headless Chromium (CLR-319), for agents that render or screenshot a page
# without downloading a browser: Debian's package, as Google ships no
# linux/arm64 Chrome and Playwright's own download needs the network at run
# time. The variables point Puppeteer and Playwright at it; Playwright still
# needs chromium.launch({ executablePath: process.env.CHROME_PATH }). The
# flags file adds to every launch: --no-sandbox, as Chromium's sandbox needs
# new user namespaces, which the run container's seccomp profile, no
# capabilities and no-new-privileges refuse; the container is the sandbox and
# a renderer gets no more than the agent already has.
# --disable-background-networking, for fewer update and Google requests.
# --disable-dev-shm-usage, as Docker's /dev/shm is 64 MB. The file also adds,
# for Chromium only, the Google service hosts it still asks for at start
# (CLR-320) to no_proxy, so
# they go direct and fail at DNS on the run's internal network instead of
# reaching the egress proxy as refused hosts a person is asked about. Exact
# hosts, not domains: a page's own fonts.googleapis.com must still reach the
# proxy.
FROM node:22.24.0-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e AS node

FROM php:8.4.29-cli-bookworm@sha256:eec8e51a94704052a2f2bee0eac0338b2b7c232428c0a6cc5f7d3374165de4bf

COPY --from=mlocati/php-extension-installer:2.13.4@sha256:584fcc217b94a10187367552f6571cd8680ee4bf22bd752f1087a7d55e35e7de /usr/bin/install-php-extensions /usr/local/bin/
COPY --from=composer:2.11.4@sha256:e9b7acaf51666397cca0df2e570b7e1bf01a3bb8154737244025b6e215baaa0e /usr/bin/composer /usr/local/bin/composer
# Node without the image's yarn. Its commands are links, which COPY would
# replace by the files they point at, so the RUN below makes them again.
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/include/node /usr/local/include/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl git procps unzip \
        chromium fonts-liberation fonts-noto-color-emoji \
    && rm -rf /var/lib/apt/lists/* \
    && ln -s node /usr/local/bin/nodejs \
    && ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
    && ln -s ../lib/node_modules/corepack/dist/corepack.js /usr/local/bin/corepack \
    && install-php-extensions bcmath gd intl pdo_mysql zip \
    && echo 'memory_limit = -1' > /usr/local/etc/php/conf.d/memory-limit.ini \
    && printf '%s\n' \
        'export CHROMIUM_FLAGS="$CHROMIUM_FLAGS --no-sandbox --disable-background-networking --disable-dev-shm-usage"' \
        'export no_proxy="${no_proxy:+$no_proxy,}clients2.google.com,accounts.google.com,update.googleapis.com,redirector.gvt1.com"' \
        > /etc/chromium.d/no-sandbox \
    && useradd --create-home --uid 1000 runner

ENV CHROME_PATH=/usr/bin/chromium \
    PUPPETEER_EXECUTABLE_PATH=/usr/bin/chromium \
    PUPPETEER_SKIP_DOWNLOAD=1 \
    PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1

USER runner
