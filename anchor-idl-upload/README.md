# anchor-idl-upload

Uploads an Anchor IDL or a `security.json` on chain, and publishes a `solana-verify`
build verification. The signer can come from a keypair file (`-k`) or from the same
secrets-manager config apex-bridge uses (`-key-config`).

Build: `go build -o anchor-idl-upload .` (Go 1.27.3; with `GOTOOLCHAIN=auto` an older
`go` downloads it). Go 1.27's zlib compresses differently from the Go 1.24 builds, so an
IDL uploaded by an older binary is rewritten once on its next upload, even if unchanged.

## Signer sources

| Flag | Meaning |
|---|---|
| `-k <file>` | solana-keygen JSON keypair |
| `-key-config <file>` | apex-bridge `--key-config` file (`aws-ssm`, `gcp-ssm`, `hashicorp-vault`, `local`) |
| `-key-name <name>` | secret read from `-key-config`, as `other_<name>`; default `solana_admin` (the apex-bridge Solana admin key) |
| `-p <file>` / `-fee-payer-key-name <name>` | separate fee payer; defaults to the authority |

Use either `-k` or `-key-config`, not both. With `aws-ssm` the secret is read from
`<extra.ssm-parameter-path>/<name>/other_<key-name>` using the standard AWS credential
chain (`AWS_PROFILE`, env vars, or the instance role).

## IDL and security.json

```bash
anchor-idl-upload -key-config key-config.json -url <rpc> -estimate target/idl/my_program.json
anchor-idl-upload -key-config key-config.json -url <rpc> target/idl/my_program.json
anchor-idl-upload -key-config key-config.json -url <rpc> -security -program <program-id> security.json
```

## Build verification (`verify`)

Runs `solana-verify verify-from-repo`, signed by the program's upgrade authority.
Needs `solana-verify` and Docker on `PATH`.

```bash
anchor-idl-upload verify \
  -key-config key-config.json \
  -url https://api.mainnet-beta.solana.com \
  -program-id <program-id> \
  -repo https://github.com/<org>/<repo> \
  -commit-hash <commit the deployed .so was built from> \
  -arch v3 \
  -library-name <crate_lib_name> \
  -remote
```

- Refuses to run unless the signer is the upgrade authority (`-allow-non-authority` overrides).
- Prints the signer balance; the verify PDA costs about 0.003 SOL of reclaimable rent plus fees.
- `-arch` is required because `solana-verify` silently defaults to `v0`.
- `-remote` does not pass `--remote` to solana-verify (0.4.15 rejects it as deprecated). After a
  successful upload it runs `solana-verify remote submit-job --program-id <id> --uploader <signer>`,
  which queues the public OtterSec rebuild; the key file is already wiped by then.
- `-dry-run` loads the key, checks the authority and prints the command without running it.
- A key from `-key-config` is written to a hidden `0600` file (`.sol-tool-verify-*.json`) in
  the current directory only while `solana-verify` runs, then overwritten and removed, also on
  Ctrl-C, SIGTERM and SIGHUP. A `-k` keypair is passed to `solana-verify` as is, with no copy.
- Other flags: `-compute-unit-price`, `-mount-path`, `-skip-build`, `-y`, and
  `-- <cargo-build-sbf args>`.
