# syntax=docker/dockerfile:1
# Build + deploy an Anchor program and publish its IDL on-chain.
#
# Build:  docker build -t anchor-deployer .
# Run:    docker run --rm \
#           -v $(pwd):/workspace \
#           -v ~/.config/solana/id.json:/root/.config/solana/id.json:ro \
#           -e RPC_URL=https://api.devnet.solana.com \
#           -e PROGRAM_NAME=my_program \
#           anchor-deployer

FROM rust:1.89-slim-bookworm

ARG SOLANA_VERSION=3.0.13
ARG ANCHOR_VERSION=0.32.1
ARG NODE_VERSION=20

ENV DEBIAN_FRONTEND=noninteractive \
    PATH="/root/.local/share/solana/install/active_release/bin:/root/.cargo/bin:${PATH}"

RUN apt-get update && apt-get install -y --no-install-recommends \
        curl ca-certificates build-essential pkg-config libssl-dev \
        libudev-dev git bzip2 \
    && rm -rf /var/lib/apt/lists/*

# Node + yarn (Anchor uses them for tests/scripts and IDL tooling)
RUN curl -fsSL https://deb.nodesource.com/setup_${NODE_VERSION}.x | bash - \
    && apt-get install -y --no-install-recommends nodejs \
    && npm install -g yarn \
    && rm -rf /var/lib/apt/lists/*

# Solana (Agave) CLI
RUN curl -sSfL https://release.anza.xyz/v${SOLANA_VERSION}/install | sh -s - v${SOLANA_VERSION}

# Anchor CLI (build from source — AVM prebuilts need GLIBC 2.39, Bookworm has 2.36)
RUN cargo install --git https://github.com/coral-xyz/anchor \
    anchor-cli --tag v${ANCHOR_VERSION} --locked

WORKDIR /workspace

COPY entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
