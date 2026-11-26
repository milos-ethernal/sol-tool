package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
)

func (u *uploader) uploadSecurity(ctx context.Context, securityPath, programIDOverride string) error {
	packed, err := packSecurityFile(securityPath)
	if err != nil {
		return err
	}
	if packed.AccountDataLen > pmpReallocLimit {
		return fmt.Errorf("compressed security metadata is %d bytes; inline upload supports at most %d", packed.AccountDataLen, pmpReallocLimit)
	}

	programID, err := resolveSecurityProgramID(securityPath, programIDOverride)
	if err != nil {
		return err
	}

	if err := u.ensureProgramDeployed(ctx, programID); err != nil {
		return err
	}
	programData, err := fetchProgramDataAddress(programID)
	if err != nil {
		return err
	}
	if err := u.ensureUpgradeAuthority(ctx, programID); err != nil {
		return err
	}

	metadataPDA, _, err := findCanonicalMetadataPDA(programID, securitySeed)
	if err != nil {
		return err
	}

	exists, currentDataLen, mutable, err := u.metadataAccountState(ctx, metadataPDA)
	if err != nil {
		return err
	}

	fmt.Printf("program:           %s\n", programID)
	fmt.Printf("metadata account:  %s\n", metadataPDA)
	fmt.Printf("upgrade authority: %s\n", u.authority.PublicKey())
	fmt.Printf("fee payer:         %s\n", u.feePayer.PublicKey())
	fmt.Printf("raw file:          %d bytes\n", len(packed.RawBytes))
	fmt.Printf("compressed data:   %d bytes\n", len(packed.Compressed))

	if exists {
		if !mutable {
			return fmt.Errorf("security metadata account %s is immutable", metadataPDA)
		}
		fmt.Println("mode: update security metadata (program-metadata set-data)")
		return u.updateSecurityMetadata(ctx, metadataPDA, programID, programData, packed, currentDataLen)
	}

	fmt.Println("mode: initialize security metadata (program-metadata initialize)")
	return u.createSecurityMetadata(ctx, metadataPDA, programID, programData, packed)
}

func resolveSecurityProgramID(securityPath, programIDOverride string) (solana.PublicKey, error) {
	if programIDOverride != "" {
		return solana.PublicKeyFromBase58(programIDOverride)
	}
	return solana.PublicKey{}, fmt.Errorf("security uploads require -program <program-id>")
}

func fetchProgramDataAddress(programID solana.PublicKey) (solana.PublicKey, error) {
	programData, _, err := solana.FindProgramAddress(
		[][]byte{programID.Bytes()},
		solana.BPFLoaderUpgradeableProgramID,
	)
	return programData, err
}

func (u *uploader) metadataAccountState(ctx context.Context, metadata solana.PublicKey) (exists bool, dataLen int, mutable bool, err error) {
	acc, err := u.client.GetAccountInfo(ctx, metadata)
	if err != nil {
		if errors.Is(err, rpc.ErrNotFound) {
			return false, 0, false, nil
		}
		return false, 0, false, err
	}
	if acc == nil || acc.Value == nil {
		return false, 0, false, nil
	}
	if !acc.Value.Owner.Equals(programMetadataProgramID) {
		return false, 0, false, fmt.Errorf("account %s exists but is not owned by program-metadata", metadata)
	}
	data := acc.Value.Data.GetBinary()
	dataLen, err = parseMetadataDataLength(data)
	if err != nil {
		return true, 0, false, err
	}
	mutable, err = parseMetadataMutable(data)
	if err != nil {
		return true, dataLen, false, err
	}
	return true, dataLen, mutable, nil
}

func (u *uploader) createSecurityMetadata(
	ctx context.Context,
	metadata, programID, programData solana.PublicKey,
	packed packedSecurityData,
) error {
	rent, err := u.client.GetMinimumBalanceForRentExemption(ctx, pmpAccountSize(packed.AccountDataLen), rpc.CommitmentConfirmed)
	if err != nil {
		return err
	}

	initIx, err := u.buildInitializeInstruction(
		metadata,
		u.authority.PublicKey(),
		programID,
		programData,
		securitySeed,
		packed.Format,
		packed.Compressed,
	)
	if err != nil {
		return err
	}

	instructions := []solana.Instruction{
		u.transferLamportsInstruction(rent, u.feePayer.PublicKey(), metadata),
		initIx,
	}
	if err := u.sendAndConfirm(ctx, instructions, u.authority); err != nil {
		return fmt.Errorf("initialize security metadata: %w", err)
	}
	fmt.Println("security metadata upload complete")
	return nil
}

func (u *uploader) updateSecurityMetadata(
	ctx context.Context,
	metadata, programID, programData solana.PublicKey,
	packed packedSecurityData,
	currentDataLen int,
) error {
	extraRent, err := rentForDataGrowth(ctx, u.client, currentDataLen, packed.AccountDataLen)
	if err != nil {
		return err
	}

	var instructions []solana.Instruction
	if extraRent > 0 {
		instructions = append(instructions, u.transferLamportsInstruction(extraRent, u.feePayer.PublicKey(), metadata))
	}
	instructions = append(instructions, u.buildSetDataInstruction(
		metadata,
		u.authority.PublicKey(),
		programID,
		programData,
		packed.Format,
		packed.Compressed,
	))
	if packed.AccountDataLen < currentDataLen {
		instructions = append(instructions, u.buildTrimInstruction(
			metadata,
			u.authority.PublicKey(),
			programID,
			programData,
			u.feePayer.PublicKey(),
		))
	}

	if err := u.sendAndConfirm(ctx, instructions, u.authority); err != nil {
		return fmt.Errorf("update security metadata: %w", err)
	}
	fmt.Println("security metadata upload complete")
	return nil
}
