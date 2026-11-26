package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
)

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func feePayerPathOrDefault(feePayerPath, authorityPath string) string {
	if feePayerPath != "" {
		return feePayerPath
	}
	return authorityPath
}

func loadKeypair(path string) (solana.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw []byte
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode keypair json: %w", err)
	}
	if len(raw) != 64 {
		return nil, fmt.Errorf("expected 64-byte keypair, got %d bytes", len(raw))
	}
	return solana.PrivateKey(raw), nil
}

func dedupeSigners(signers []solana.PrivateKey) []solana.PrivateKey {
	seen := make(map[solana.PublicKey]struct{}, len(signers))
	out := make([]solana.PrivateKey, 0, len(signers))
	for _, signer := range signers {
		pk := signer.PublicKey()
		if _, ok := seen[pk]; ok {
			continue
		}
		seen[pk] = struct{}{}
		out = append(out, signer)
	}
	return out
}

func fetchUpgradeAuthority(ctx context.Context, client *rpc.Client, programID solana.PublicKey) (solana.PublicKey, error) {
	programDataAddress, _, err := solana.FindProgramAddress(
		[][]byte{programID.Bytes()},
		solana.BPFLoaderUpgradeableProgramID,
	)
	if err != nil {
		return solana.PublicKey{}, err
	}

	acc, err := client.GetAccountInfo(ctx, programDataAddress)
	if err != nil {
		return solana.PublicKey{}, fmt.Errorf("fetch program data account: %w", err)
	}
	if acc == nil || acc.Value == nil {
		return solana.PublicKey{}, fmt.Errorf("program data account not found for %s", programID)
	}

	data := acc.Value.Data.GetBinary()
	// ProgramData: u32 tag (3) + u64 slot + Option<Pubkey> upgrade_authority
	if len(data) < 45 {
		return solana.PublicKey{}, fmt.Errorf("program data account too small")
	}
	if binary.LittleEndian.Uint32(data[0:4]) != 3 {
		return solana.PublicKey{}, fmt.Errorf("unexpected program data tag %d", binary.LittleEndian.Uint32(data[0:4]))
	}
	if data[12] == 0 {
		return solana.PublicKey{}, fmt.Errorf("program has no upgrade authority (immutable)")
	}
	var authority solana.PublicKey
	copy(authority[:], data[13:45])
	return authority, nil
}

func isRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "429") ||
		strings.Contains(strings.ToLower(err.Error()), "too many requests")
}

func isNonRetryableSendError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Transaction simulation failed") ||
		strings.Contains(msg, "ProgramFailedToComplete") ||
		strings.Contains(msg, "InstructionError")
}
