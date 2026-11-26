package main

import (
	"context"
	"fmt"
	"math"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
)

type uploadMode string

const (
	uploadModeInit    uploadMode = "init"
	uploadModeUpgrade uploadMode = "upgrade"
)

// AuthorityFundingEstimate is the SOL the upgrade authority must hold.
type AuthorityFundingEstimate struct {
	Mode              uploadMode
	ProgramID         solana.PublicKey
	Authority         solana.PublicKey
	IDLAccount        solana.PublicKey
	CompressedIDLBytes int
	IDLBufferBytes    uint64
	InitialAccountBytes uint64
	FinalAccountBytes   uint64
	ResizeSteps         int
	WriteTransactions   int

	// NetRentLamports is permanently transferred from authority to on-chain accounts.
	NetRentLamports uint64
	// PeakRentLamports is the maximum lamports authority must have available at once.
	PeakRentLamports uint64
	// CurrentBalanceLamports is the authority balance when fetched from RPC (optional).
	CurrentBalanceLamports *uint64
	// AdditionalLamports is max(0, PeakRentLamports - current balance) when balance is known.
	AdditionalLamports *uint64
}

func (e AuthorityFundingEstimate) NetRentSOL() float64 {
	return lamportsToSOL(e.NetRentLamports)
}

func (e AuthorityFundingEstimate) PeakSOL() float64 {
	return lamportsToSOL(e.PeakRentLamports)
}

func lamportsToSOL(lamports uint64) float64 {
	return float64(lamports) / float64(solana.LAMPORTS_PER_SOL)
}

func idlAccountSpacePlan(compressedLen int) (bufferBytes uint64, initialBytes uint64, finalBytes uint64, resizeSteps int, err error) {
	bufferBytes, err = idlDataLenForCreate(compressedLen)
	if err != nil {
		return 0, 0, 0, 0, err
	}

	// Matches anchor/cli create_idl_account sizing:
	// - create allocates min(44 + bufferBytes, 10_000)
	// - resize grows account byte-length toward bufferBytes (not 44+bufferBytes)
	initialBytes = uint64(math.Min(float64(idlHeaderSize+bufferBytes), float64(maxCreatePerTx)))
	finalBytes = bufferBytes
	resizeSteps = resizeInstructionCount(bufferBytes)
	return bufferBytes, initialBytes, finalBytes, resizeSteps, nil
}

func rentExemptLamports(ctx context.Context, client *rpc.Client, space uint64) (uint64, error) {
	return client.GetMinimumBalanceForRentExemption(ctx, space, rpc.CommitmentConfirmed)
}

func authorityRentForInit(ctx context.Context, client *rpc.Client, initialBytes, finalBytes uint64, resizeSteps int) (net uint64, peak uint64, err error) {
	initialRent, err := rentExemptLamports(ctx, client, initialBytes)
	if err != nil {
		return 0, 0, err
	}
	net = initialRent
	peak = initialRent

	currentBytes := initialBytes
	currentRent := initialRent
	for i := 0; i < resizeSteps; i++ {
		growth := uint64(math.Min(float64(finalBytes-currentBytes), float64(maxCreatePerTx)))
		if growth == 0 {
			break
		}
		newBytes := currentBytes + growth
		newRent, err := rentExemptLamports(ctx, client, newBytes)
		if err != nil {
			return 0, 0, err
		}
		transfer := newRent - currentRent
		net += transfer
		peak += transfer
		currentBytes = newBytes
		currentRent = newRent
	}
	return net, peak, nil
}

func authorityRentForUpgrade(ctx context.Context, client *rpc.Client, bufferAccountBytes uint64) (net uint64, peak uint64, err error) {
	bufferRent, err := rentExemptLamports(ctx, client, bufferAccountBytes)
	if err != nil {
		return 0, 0, err
	}
	// Buffer rent is returned to authority when the buffer account is closed.
	return 0, bufferRent, nil
}

func (u *uploader) estimate(ctx context.Context, idlPath, programIDOverride string) (AuthorityFundingEstimate, error) {
	compressed, programID, err := prepareIDLBytes(idlPath)
	if err != nil {
		return AuthorityFundingEstimate{}, err
	}
	if programIDOverride != "" {
		programID, err = solana.PublicKeyFromBase58(programIDOverride)
		if err != nil {
			return AuthorityFundingEstimate{}, fmt.Errorf("invalid --program: %w", err)
		}
	}

	idlAddress, err := idlAccountAddress(programID)
	if err != nil {
		return AuthorityFundingEstimate{}, err
	}

	exists, err := u.idlAccountExists(ctx, idlAddress)
	if err != nil {
		return AuthorityFundingEstimate{}, err
	}

	bufferBytes, initialBytes, finalBytes, resizeSteps, err := idlAccountSpacePlan(len(compressed))
	if err != nil {
		return AuthorityFundingEstimate{}, err
	}

	est := AuthorityFundingEstimate{
		ProgramID:           programID,
		Authority:           u.authority.PublicKey(),
		IDLAccount:          idlAddress,
		CompressedIDLBytes:  len(compressed),
		IDLBufferBytes:      bufferBytes,
		InitialAccountBytes: initialBytes,
		FinalAccountBytes:   finalBytes,
		ResizeSteps:         resizeSteps,
		WriteTransactions:   (len(compressed) + maxWriteChunk - 1) / maxWriteChunk,
	}

	if exists {
		est.Mode = uploadModeUpgrade
		bufferAccountBytes := uint64(idlHeaderSize + len(compressed))
		est.NetRentLamports, est.PeakRentLamports, err = authorityRentForUpgrade(ctx, u.client, bufferAccountBytes)
	} else {
		est.Mode = uploadModeInit
		est.NetRentLamports, est.PeakRentLamports, err = authorityRentForInit(ctx, u.client, initialBytes, finalBytes, resizeSteps)
	}
	if err != nil {
		return AuthorityFundingEstimate{}, err
	}

	balance, err := u.client.GetBalance(ctx, u.authority.PublicKey(), rpc.CommitmentConfirmed)
	if err == nil {
		est.CurrentBalanceLamports = &balance.Value
		if balance.Value >= est.PeakRentLamports {
			zero := uint64(0)
			est.AdditionalLamports = &zero
		} else {
			needed := est.PeakRentLamports - balance.Value
			est.AdditionalLamports = &needed
		}
	}

	return est, nil
}

func printEstimate(est AuthorityFundingEstimate) {
	fmt.Printf("mode:                  %s\n", est.Mode)
	fmt.Printf("program:               %s\n", est.ProgramID)
	fmt.Printf("upgrade authority:     %s\n", est.Authority)
	fmt.Printf("idl account:           %s\n", est.IDLAccount)
	fmt.Printf("compressed idl:        %d bytes\n", est.CompressedIDLBytes)
	fmt.Printf("idl data buffer:       %d bytes\n", est.IDLBufferBytes)
	fmt.Printf("idl account space:     %d bytes (initial %d, final %d)\n", est.FinalAccountBytes, est.InitialAccountBytes, est.FinalAccountBytes)
	fmt.Printf("resize steps:          %d\n", est.ResizeSteps)
	fmt.Printf("write transactions:    %d\n", est.WriteTransactions)
	fmt.Printf("net rent (authority):  %d lamports (%.9f SOL)\n", est.NetRentLamports, est.NetRentSOL())
	fmt.Printf("peak lamports needed:  %d lamports (%.9f SOL)\n", est.PeakRentLamports, est.PeakSOL())

	switch est.Mode {
	case uploadModeInit:
		fmt.Println("note: init permanently locks net rent in the idl account.")
	case uploadModeUpgrade:
		fmt.Println("note: upgrade peak is temporary buffer rent, returned when buffer is closed.")
	}

	if est.CurrentBalanceLamports != nil {
		fmt.Printf("authority balance:     %d lamports (%.9f SOL)\n", *est.CurrentBalanceLamports, lamportsToSOL(*est.CurrentBalanceLamports))
	}
	if est.AdditionalLamports != nil {
		fmt.Printf("additional required:   %d lamports (%.9f SOL)\n", *est.AdditionalLamports, lamportsToSOL(*est.AdditionalLamports))
	}
}
