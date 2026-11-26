#!/usr/bin/env bash
set -euo pipefail

# Config via env vars, with sane defaults
RPC_URL="${RPC_URL:-https://api.devnet.solana.com}"
KEYPAIR="${KEYPAIR:-/root/.config/solana/id.json}"
PROGRAM_NAME="${PROGRAM_NAME:-}"          # e.g. my_program (snake_case crate name)
PROGRAM_ID="${PROGRAM_ID:-}"              # optional; derived from keypair/Anchor.toml if empty
PRIORITY_FEE="${PRIORITY_FEE:-}"          # optional, micro-lamports per CU

if [[ ! -f "$KEYPAIR" ]]; then
  echo "ERROR: keypair not found at $KEYPAIR. Mount it, e.g.:"
  echo "  -v ~/.config/solana/id.json:/root/.config/solana/id.json:ro"
  exit 1
fi

solana config set --url "$RPC_URL" --keypair "$KEYPAIR" >/dev/null
echo "Wallet:  $(solana address)"
echo "Balance: $(solana balance)"
echo "RPC:     $RPC_URL"



# Work out program name / ID if not provided
if [[ -z "$PROGRAM_NAME" ]]; then
  PROGRAM_NAME=$(ls target/idl/*.json | head -n1 | xargs -n1 basename | sed 's/\.json$//')
  echo "PROGRAM_NAME not set, using: $PROGRAM_NAME"
fi

IDL_PATH="target/idl/${PROGRAM_NAME}.json"
if [[ ! -f "$IDL_PATH" ]]; then
  echo "ERROR: IDL not found at $IDL_PATH"
  exit 1
fi

if [[ -z "$PROGRAM_ID" ]]; then
  PROGRAM_ID=$(solana address -k "target/deploy/${PROGRAM_NAME}-keypair.json")
fi
echo "Program: $PROGRAM_ID"

DEPLOY_ARGS=(--provider.cluster "$RPC_URL" --provider.wallet "$KEYPAIR")
if [[ -n "$PRIORITY_FEE" ]]; then
  DEPLOY_ARGS+=(-- --with-compute-unit-price "$PRIORITY_FEE")
fi

echo "==> publishing IDL"
if anchor idl fetch "$PROGRAM_ID" --provider.cluster "$RPC_URL" >/dev/null 2>&1; then
  echo "IDL account exists, upgrading"
  anchor idl upgrade --filepath "$IDL_PATH" "$PROGRAM_ID" \
    --provider.cluster "$RPC_URL" --provider.wallet "$KEYPAIR"
else
  echo "No IDL account found, initializing"
  anchor idl init --filepath "$IDL_PATH" "$PROGRAM_ID" \
    --provider.cluster "$RPC_URL" --provider.wallet "$KEYPAIR"
fi

echo "==> done. Verify with: anchor idl fetch $PROGRAM_ID --provider.cluster $RPC_URL"
