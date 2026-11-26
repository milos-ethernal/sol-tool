package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/rpc"
)

// Program Metadata Program (PMP) — same program used by:
// npx @solana-program/program-metadata write security <program> ./security.json
var programMetadataProgramID = solana.MustPublicKeyFromBase58("ProgM6JCCvbYkfKqJYHePx4xxSUSqJp7rh8Lyv7nk7S")

const (
	securitySeed           = "security"
	pmpAccountHeaderLength = 96
	pmpReallocLimit        = 10_240

	pmpEncodingUTF8  = 1
	pmpCompressionZlib = 2
	pmpFormatJSON    = 1
	pmpDataSourceDirect = 0

	pmpIxInitialize = 1
	pmpIxSetData    = 3
	pmpIxTrim       = 5
)

type packedSecurityData struct {
	RawBytes       []byte
	Compressed     []byte
	Format         uint8
	AccountDataLen int
}

func encodePMPSeed(seed string) ([]byte, error) {
	if len(seed) > 16 {
		return nil, fmt.Errorf("seed %q exceeds 16 bytes", seed)
	}
	out := make([]byte, 16)
	copy(out, []byte(seed))
	return out, nil
}

func findCanonicalMetadataPDA(programID solana.PublicKey, seed string) (solana.PublicKey, uint8, error) {
	seedBytes, err := encodePMPSeed(seed)
	if err != nil {
		return solana.PublicKey{}, 0, err
	}
	return solana.FindProgramAddress(
		[][]byte{programID.Bytes(), seedBytes},
		programMetadataProgramID,
	)
}

func packSecurityFile(path string) (packedSecurityData, error) {
	raw, err := readFile(path)
	if err != nil {
		return packedSecurityData{}, err
	}

	var compressed bytes.Buffer
	w := zlib.NewWriter(&compressed)
	if _, err := w.Write(raw); err != nil {
		return packedSecurityData{}, err
	}
	if err := w.Close(); err != nil {
		return packedSecurityData{}, err
	}

	format := pmpFormatNone(path)
	return packedSecurityData{
		RawBytes:       raw,
		Compressed:     compressed.Bytes(),
		Format:         format,
		AccountDataLen: len(compressed.Bytes()),
	}, nil
}

func pmpFormatNone(path string) uint8 {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		return pmpFormatJSON
	default:
		return 0
	}
}

func pmpAccountSize(dataLen int) uint64 {
	return uint64(pmpAccountHeaderLength + dataLen)
}

func encodeInitializeData(seed string, format uint8, compressed []byte) ([]byte, error) {
	seedBytes, err := encodePMPSeed(seed)
	if err != nil {
		return nil, err
	}

	data := make([]byte, 0, 21+len(compressed))
	data = append(data, pmpIxInitialize)
	data = append(data, seedBytes...)
	data = append(data, pmpEncodingUTF8, pmpCompressionZlib, format, pmpDataSourceDirect)
	data = append(data, compressed...)
	return data, nil
}

func encodeSetDataData(format uint8, compressed []byte) []byte {
	data := make([]byte, 0, 5+len(compressed))
	data = append(data, pmpIxSetData, pmpEncodingUTF8, pmpCompressionZlib, format, pmpDataSourceDirect)
	data = append(data, compressed...)
	return data
}

func parseMetadataDataLength(accountData []byte) (int, error) {
	if len(accountData) < pmpAccountHeaderLength {
		return 0, fmt.Errorf("metadata account too small (%d bytes)", len(accountData))
	}
	return len(accountData) - pmpAccountHeaderLength, nil
}

func parseMetadataMutable(accountData []byte) (bool, error) {
	if len(accountData) < 66 {
		return false, fmt.Errorf("metadata account too small")
	}
	// discriminator(1) + program(32) + authority option zeroes(32) => mutable at offset 65
	return accountData[65] != 0, nil
}

func decompressSecurityPayload(compressed []byte) ([]byte, error) {
	r, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func (u *uploader) transferLamportsInstruction(
	amount uint64,
	from, to solana.PublicKey,
) solana.Instruction {
	return system.NewTransferInstruction(amount, from, to).Build()
}

func (u *uploader) buildInitializeInstruction(
	metadata, authority, programID, programData solana.PublicKey,
	seed string,
	format uint8,
	compressed []byte,
) (solana.Instruction, error) {
	ixData, err := encodeInitializeData(seed, format, compressed)
	if err != nil {
		return nil, err
	}
	return solana.NewInstruction(
		programMetadataProgramID,
		solana.AccountMetaSlice{
			solana.Meta(metadata).WRITE(),
			solana.Meta(authority).SIGNER(),
			solana.Meta(programID),
			solana.Meta(programData),
			solana.Meta(solana.SystemProgramID),
		},
		ixData,
	), nil
}

func (u *uploader) buildSetDataInstruction(
	metadata, authority, programID, programData solana.PublicKey,
	format uint8,
	compressed []byte,
) solana.Instruction {
	// When data is passed inline, PMP expects its own program id as the buffer
	// account sentinel (see program-metadata setData parser).
	return solana.NewInstruction(
		programMetadataProgramID,
		solana.AccountMetaSlice{
			solana.Meta(metadata).WRITE(),
			solana.Meta(authority).SIGNER(),
			solana.Meta(programMetadataProgramID),
			solana.Meta(programID),
			solana.Meta(programData),
		},
		encodeSetDataData(format, compressed),
	)
}

func (u *uploader) buildTrimInstruction(
	metadata, authority, programID, programData, destination solana.PublicKey,
) solana.Instruction {
	return solana.NewInstruction(
		programMetadataProgramID,
		solana.AccountMetaSlice{
			solana.Meta(metadata).WRITE(),
			solana.Meta(authority).SIGNER(),
			solana.Meta(programID),
			solana.Meta(programData),
			solana.Meta(destination).WRITE(),
			solana.Meta(solana.SysVarRentPubkey),
		},
		[]byte{pmpIxTrim},
	)
}

func rentForDataGrowth(ctx context.Context, client *rpc.Client, oldLen, newLen int) (uint64, error) {
	if newLen <= oldLen {
		return 0, nil
	}
	return client.GetMinimumBalanceForRentExemption(ctx, uint64(newLen-oldLen), rpc.CommitmentConfirmed)
}
