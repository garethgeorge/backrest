# Prebuilt base CI container image for Backrest GitHub Actions (linux/amd64).
# Built via build/ci/build-images.sh from flake.nix packages.x86_64-linux.ci-env-core.

FROM ubuntu:24.04 AS core

LABEL org.opencontainers.image.source="https://github.com/garethgeorge/backrest"

ARG CI_ENV_PATH

# git-lfs is needed by docs.yml (docs/**/*.png); zstd speeds up actions/cache@v6.
RUN DEBIAN_FRONTEND=noninteractive apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates \
      git \
      git-lfs \
      zstd \
 && rm -rf /var/lib/apt/lists/*

# Match GitHub-hosted ubuntu-24.04 runner UID/GID (1001).
# Non-root is required so restic permission-denied tests fail as expected and
# Nix OpenSSH bypasses privsep (/var/empty, sshd user). Setting '*' unlocks the
# shadow entry so UsePAM no accepts pubkey auth.
RUN groupadd -g 1001 runner \
 && useradd -m -u 1001 -g 1001 -s /bin/bash runner \
 && usermod -p '*' runner

COPY nix-store /nix/store

RUN test -n "${CI_ENV_PATH}" \
 && test -d "${CI_ENV_PATH}/bin" \
 && mkdir -p /nix/var/nix/profiles \
 && ln -s "${CI_ENV_PATH}" /nix/var/nix/profiles/ci

ENV PATH="/nix/var/nix/profiles/ci/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
    SSL_CERT_FILE="/etc/ssl/certs/ca-certificates.crt" \
    NIX_SSL_CERT_FILE="/etc/ssl/certs/ca-certificates.crt" \
    LANG="C.UTF-8" \
    LC_ALL="C.UTF-8" \
    USER="runner" \
    LOGNAME="runner"

USER runner
