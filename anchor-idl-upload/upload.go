package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/rpc"
)

type uploader struct {
	client    *rpc.Client
	authority solana.PrivateKey
	feePayer  solana.PrivateKey
}

// newUploader loads the authority and fee payer. A fee payer with neither a path nor
// a key-config set falls back to the authority.
func newUploader(rpcURL string, authoritySrc, feePayerSrc keySource) (*uploader, error) {
	authority, err := loadSigner(authoritySrc)
	if err != nil {
		return nil, fmt.Errorf("upgrade authority keypair: %w", err)
	}

	feePayer := authority
	if feePayerSrc.path != "" || feePayerSrc.config != "" {
		feePayer, err = loadSigner(feePayerSrc)
		if err != nil {
			return nil, fmt.Errorf("fee payer keypair: %w", err)
		}
	}

	return &uploader{
		client:    rpc.New(rpcURL),
		authority: authority,
		feePayer:  feePayer,
	}, nil
}

func (u *uploader) upload(ctx context.Context, idlPath string, programIDOverride string) error {
	compressed, programID, err := prepareIDLBytes(idlPath)
	if err != nil {
		return err
	}
	if programIDOverride != "" {
		programID, err = solana.PublicKeyFromBase58(programIDOverride)
		if err != nil {
			return fmt.Errorf("invalid --program: %w", err)
		}
	}

	if err := u.ensureProgramDeployed(ctx, programID); err != nil {
		return err
	}

	idlAddress, err := idlAccountAddress(programID)
	if err != nil {
		return err
	}

	exists, err := u.idlAccountExists(ctx, idlAddress)
	if err != nil {
		return err
	}

	fmt.Printf("program:           %s\n", programID)
	fmt.Printf("idl account:       %s\n", idlAddress)
	fmt.Printf("idl authority:     %s\n", u.authority.PublicKey())
	fmt.Printf("fee payer:         %s\n", u.feePayer.PublicKey())
	fmt.Printf("compressed idl:    %d bytes\n", len(compressed))

	// Anchor lets any signer create the idl account and records it as authority;
	// every later write/upgrade is gated by that stored authority.
	if exists {
		if err := u.ensureIDLAuthority(ctx, idlAddress); err != nil {
			return err
		}
		onchain, capacity, err := u.idlOnchainData(ctx, idlAddress)
		if err != nil {
			return err
		}
		switch chooseIDLMode(onchain, compressed) {
		case idlModeUpToDate:
			fmt.Println("mode: on-chain idl already matches, nothing to do")
			return nil
		case idlModeResume:
			fmt.Printf("mode: resume idl upload (%d/%d bytes on chain match)\n", len(onchain), len(compressed))
			return u.writeChunks(ctx, programID, idlAddress, compressed)
		default:
			if len(compressed) > capacity {
				return fmt.Errorf(
					"compressed idl %d bytes exceeds idl account capacity %d bytes; close the idl account and re-init",
					len(compressed),
					capacity,
				)
			}
			fmt.Println("mode: upgrade existing idl account")
			return u.upgradeIDL(ctx, programID, idlAddress, compressed)
		}
	}

	fmt.Println("mode: initialize idl account")
	return u.initIDL(ctx, programID, idlAddress, compressed)
}

func (u *uploader) ensureProgramDeployed(ctx context.Context, programID solana.PublicKey) error {
	acc, err := u.client.GetAccountInfo(ctx, programID)
	if err != nil {
		return fmt.Errorf("fetch program account: %w", err)
	}
	if acc == nil || acc.Value == nil {
		return fmt.Errorf("program %s is not deployed on this cluster", programID)
	}
	if !acc.Value.Owner.Equals(solana.BPFLoaderUpgradeableProgramID) && !acc.Value.Executable {
		return fmt.Errorf("account %s does not look like an executable program", programID)
	}
	return nil
}

func (u *uploader) ensureUpgradeAuthority(ctx context.Context, programID solana.PublicKey) error {
	authority, err := fetchUpgradeAuthority(ctx, u.client, programID)
	if err != nil {
		return err
	}
	if !authority.Equals(u.authority.PublicKey()) {
		return fmt.Errorf(
			"upgrade authority mismatch: keypair is %s, on-chain authority is %s",
			u.authority.PublicKey(),
			authority,
		)
	}
	return nil
}

func (u *uploader) ensureIDLAuthority(ctx context.Context, idlAddress solana.PublicKey) error {
	acc, err := u.client.GetAccountInfo(ctx, idlAddress)
	if err != nil {
		return fmt.Errorf("fetch idl account: %w", err)
	}
	data := acc.Value.Data.GetBinary()
	if len(data) < idlHeaderSize {
		return fmt.Errorf("idl account too small (%d bytes)", len(data))
	}
	authority := solana.PublicKeyFromBytes(data[8:40])
	if !authority.Equals(u.authority.PublicKey()) {
		return fmt.Errorf(
			"idl authority mismatch: keypair is %s, idl account authority is %s",
			u.authority.PublicKey(),
			authority,
		)
	}
	return nil
}

func (u *uploader) idlAccountExists(ctx context.Context, idlAddress solana.PublicKey) (bool, error) {
	acc, err := u.client.GetAccountInfo(ctx, idlAddress)
	if err != nil {
		if errors.Is(err, rpc.ErrNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("fetch idl account: %w", err)
	}
	return acc != nil && acc.Value != nil, nil
}

func (u *uploader) initIDL(ctx context.Context, programID, idlAddress solana.PublicKey, compressed []byte) error {
	dataLen, err := idlDataLenForCreate(len(compressed))
	if err != nil {
		return err
	}

	programSignerKey, _, err := programSigner(programID)
	if err != nil {
		return err
	}

	var instructions []solana.Instruction
	instructions = append(instructions, solana.NewInstruction(
		programID,
		solana.AccountMetaSlice{
			// Writable: debited by create_account_with_seed CPI when fee payer != authority.
			solana.Meta(u.authority.PublicKey()).WRITE().SIGNER(),
			solana.Meta(idlAddress).WRITE(),
			solana.Meta(programSignerKey),
			solana.Meta(solana.SystemProgramID),
			solana.Meta(programID),
		},
		serializeCreate(dataLen),
	))

	for i := 0; i < resizeInstructionCount(dataLen); i++ {
		instructions = append(instructions, solana.NewInstruction(
			programID,
			solana.AccountMetaSlice{
				solana.Meta(idlAddress).WRITE(),
				solana.Meta(u.authority.PublicKey()).WRITE().SIGNER(),
				solana.Meta(solana.SystemProgramID),
			},
			serializeResize(dataLen),
		))
	}

	if err := u.sendAndConfirm(ctx, instructions, u.authority); err != nil {
		return fmt.Errorf("create idl account: %w", err)
	}

	return u.writeChunks(ctx, programID, idlAddress, compressed)
}

func (u *uploader) upgradeIDL(ctx context.Context, programID, idlAddress solana.PublicKey, compressed []byte) error {
	buffer := solana.NewWallet()
	space := 8 + 32 + 4 + len(compressed) // discriminator + authority + data_len + data
	rent, err := u.client.GetMinimumBalanceForRentExemption(ctx, uint64(space), rpc.CommitmentConfirmed)
	if err != nil {
		return fmt.Errorf("rent for buffer: %w", err)
	}

	createAccountIx := system.NewCreateAccountInstruction(
		rent,
		uint64(space),
		programID,
		u.authority.PublicKey(),
		buffer.PublicKey(),
	).Build()

	createBufferIx := solana.NewInstruction(
		programID,
		solana.AccountMetaSlice{
			solana.Meta(buffer.PublicKey()).WRITE(),
			solana.Meta(u.authority.PublicKey()).SIGNER(),
		},
		serializeCreateBuffer(),
	)

	if err := u.sendAndConfirm(ctx, []solana.Instruction{createAccountIx, createBufferIx}, u.authority, buffer.PrivateKey); err != nil {
		return fmt.Errorf("create idl buffer: %w", err)
	}

	if err := u.writeChunks(ctx, programID, buffer.PublicKey(), compressed); err != nil {
		return err
	}

	setBufferIx := solana.NewInstruction(
		programID,
		solana.AccountMetaSlice{
			solana.Meta(buffer.PublicKey()).WRITE(),
			solana.Meta(idlAddress).WRITE(),
			solana.Meta(u.authority.PublicKey()).SIGNER(),
		},
		serializeSetBuffer(),
	)
	if err := u.sendAndConfirm(ctx, []solana.Instruction{setBufferIx}, u.authority); err != nil {
		return fmt.Errorf("set idl buffer: %w", err)
	}

	closeIx := solana.NewInstruction(
		programID,
		solana.AccountMetaSlice{
			solana.Meta(buffer.PublicKey()).WRITE(),
			solana.Meta(u.authority.PublicKey()).SIGNER(),
			solana.Meta(u.authority.PublicKey()).WRITE(),
		},
		serializeClose(),
	)
	if err := u.sendAndConfirm(ctx, []solana.Instruction{closeIx}, u.authority); err != nil {
		return fmt.Errorf("close idl buffer: %w", err)
	}

	fmt.Println("idl upgrade complete")
	return nil
}

func (u *uploader) closeIDL(ctx context.Context, idlPath, programIDOverride string) error {
	programID, err := resolveProgramID(idlPath, programIDOverride)
	if err != nil {
		return err
	}

	idlAddress, err := idlAccountAddress(programID)
	if err != nil {
		return err
	}

	exists, err := u.idlAccountExists(ctx, idlAddress)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("idl account %s does not exist", idlAddress)
	}

	// Close is gated by the idl account's stored authority (has_one), not the upgrade authority.
	if err := u.ensureIDLAuthority(ctx, idlAddress); err != nil {
		return err
	}

	written, err := u.idlWrittenBytes(ctx, idlAddress)
	if err != nil {
		return err
	}

	fmt.Printf("program:           %s\n", programID)
	fmt.Printf("idl account:       %s\n", idlAddress)
	fmt.Printf("idl authority:     %s\n", u.authority.PublicKey())
	fmt.Printf("on-chain data_len: %d bytes\n", written)

	closeIx := solana.NewInstruction(
		programID,
		solana.AccountMetaSlice{
			solana.Meta(idlAddress).WRITE(),
			solana.Meta(u.authority.PublicKey()).SIGNER(),
			solana.Meta(u.authority.PublicKey()).WRITE(),
		},
		serializeClose(),
	)
	if err := u.sendAndConfirm(ctx, []solana.Instruction{closeIx}, u.authority); err != nil {
		return fmt.Errorf("close idl account: %w", err)
	}

	fmt.Printf("closed idl account %s; rent returned to %s\n", idlAddress, u.authority.PublicKey())
	return nil
}

type idlMode int

const (
	idlModeUpToDate idlMode = iota
	idlModeResume
	idlModeUpgrade
)

// chooseIDLMode resumes only when the on-chain bytes are a strict prefix of the
// local idl; any other difference goes through a buffer so the live idl is never
// appended to in place.
func chooseIDLMode(onchain, compressed []byte) idlMode {
	switch {
	case bytes.Equal(onchain, compressed):
		return idlModeUpToDate
	case len(onchain) < len(compressed) && bytes.HasPrefix(compressed, onchain):
		return idlModeResume
	default:
		return idlModeUpgrade
	}
}

// idlOnchainData returns the compressed idl stored in target and the account's data capacity.
func (u *uploader) idlOnchainData(ctx context.Context, target solana.PublicKey) ([]byte, int, error) {
	acc, err := u.client.GetAccountInfo(ctx, target)
	if err != nil {
		return nil, 0, fmt.Errorf("fetch idl account: %w", err)
	}
	data := acc.Value.Data.GetBinary()
	if len(data) < idlHeaderSize {
		return nil, 0, fmt.Errorf("idl account too small (%d bytes)", len(data))
	}
	dataLen := int(binary.LittleEndian.Uint32(data[40:44]))
	if idlHeaderSize+dataLen > len(data) {
		return nil, 0, fmt.Errorf("idl data_len %d exceeds account size %d", dataLen, len(data))
	}
	return data[idlHeaderSize : idlHeaderSize+dataLen], len(data) - idlHeaderSize, nil
}

func (u *uploader) idlWrittenBytes(ctx context.Context, target solana.PublicKey) (int, error) {
	acc, err := u.client.GetAccountInfo(ctx, target)
	if err != nil {
		if errors.Is(err, rpc.ErrNotFound) {
			return 0, nil
		}
		return 0, err
	}
	if acc == nil || acc.Value == nil {
		return 0, nil
	}
	data := acc.Value.Data.GetBinary()
	if len(data) < idlHeaderSize {
		return 0, nil
	}
	return int(binary.LittleEndian.Uint32(data[40:44])), nil
}

func (u *uploader) writeChunks(ctx context.Context, programID, target solana.PublicKey, compressed []byte) error {
	offset, err := u.idlWrittenBytes(ctx, target)
	if err != nil {
		return fmt.Errorf("read idl write offset: %w", err)
	}
	if offset > len(compressed) {
		return fmt.Errorf("on-chain idl data_len %d exceeds compressed idl %d bytes; account may be corrupted from duplicate writes", offset, len(compressed))
	}
	if offset > 0 {
		fmt.Printf("resuming idl write at byte %d/%d\n", offset, len(compressed))
	}

	for offset < len(compressed) {
		end := offset + maxWriteChunk
		if end > len(compressed) {
			end = len(compressed)
		}
		chunk := compressed[offset:end]

		ix := solana.NewInstruction(
			programID,
			solana.AccountMetaSlice{
				solana.Meta(target).WRITE(),
				solana.Meta(u.authority.PublicKey()).SIGNER(),
			},
			serializeWrite(chunk),
		)

		fmt.Printf("writing idl bytes %d-%d/%d\n", offset, end, len(compressed))
		if err := u.sendAndConfirm(ctx, []solana.Instruction{ix}, u.authority); err != nil {
			return fmt.Errorf("write idl chunk at offset %d: %w", offset, err)
		}
		offset = end
	}
	fmt.Println("idl upload complete")
	return nil
}

func (u *uploader) sendAndConfirm(ctx context.Context, instructions []solana.Instruction, signers ...solana.PrivateKey) error {
	sig, err := u.sendTransaction(ctx, instructions, signers...)
	if err != nil {
		return err
	}
	return u.waitForConfirmation(ctx, sig)
}

func (u *uploader) sendTransaction(ctx context.Context, instructions []solana.Instruction, signers ...solana.PrivateKey) (solana.Signature, error) {
	const maxAttempts = 20
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		recent, err := u.client.GetLatestBlockhash(ctx, rpc.CommitmentFinalized)
		if err != nil {
			return solana.Signature{}, err
		}

		tx, err := solana.NewTransaction(
			instructions,
			recent.Value.Blockhash,
			solana.TransactionPayer(u.feePayer.PublicKey()),
		)
		if err != nil {
			return solana.Signature{}, err
		}

		unique := dedupeSigners(append([]solana.PrivateKey{u.feePayer}, signers...))
		if _, err := tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
			for _, signer := range unique {
				if signer.PublicKey().Equals(key) {
					k := signer
					return &k
				}
			}
			return nil
		}); err != nil {
			return solana.Signature{}, err
		}

		time.Sleep(10 * time.Second)

		sig, err := u.client.SendTransactionWithOpts(ctx, tx, rpc.TransactionOpts{
			SkipPreflight:       false,
			PreflightCommitment: rpc.CommitmentConfirmed,
		})
		if err == nil {
			return sig, nil
		}
		lastErr = err
		if isNonRetryableSendError(err) {
			return solana.Signature{}, err
		}
		if attempt == maxAttempts-1 {
			break
		}
		fmt.Printf("send failed (%v), retrying...\n", err)
		time.Sleep(time.Duration(attempt+1) * time.Second)
	}
	return solana.Signature{}, lastErr
}

func (u *uploader) waitForConfirmation(ctx context.Context, sig solana.Signature) error {
	deadline := time.Now().Add(3 * time.Minute)
	backoff := 500 * time.Millisecond

	for time.Now().Before(deadline) {
		statuses, err := u.client.GetSignatureStatuses(ctx, true, sig)
		if err != nil {
			if isRateLimitError(err) {
				fmt.Printf("rate limited polling %s, backing off...\n", sig)
				time.Sleep(backoff)
				if backoff < 5*time.Second {
					backoff += 500 * time.Millisecond
				}
				continue
			}
			return err
		}
		backoff = 500 * time.Millisecond

		if len(statuses.Value) == 0 || statuses.Value[0] == nil {
			time.Sleep(backoff)
			continue
		}
		status := statuses.Value[0]
		if status.Err != nil {
			return fmt.Errorf("transaction %s failed: %v", sig, status.Err)
		}
		if status.ConfirmationStatus == rpc.ConfirmationStatusConfirmed || status.ConfirmationStatus == rpc.ConfirmationStatusFinalized {
			fmt.Printf("confirmed %s\n", sig)
			return nil
		}
		time.Sleep(backoff)
	}
	return fmt.Errorf("timed out waiting for %s", sig)
}
