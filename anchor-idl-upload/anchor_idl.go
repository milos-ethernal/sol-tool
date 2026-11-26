package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"

	"github.com/gagliardetto/solana-go"
)

// Anchor IDL instruction tag: first 8 bytes of sha256("anchor:idl").
var idlIXTag = []byte{64, 244, 188, 120, 167, 233, 105, 10}

const (
	idlInstructionCreate       uint8 = 0
	idlInstructionCreateBuffer uint8 = 1
	idlInstructionWrite        uint8 = 2
	idlInstructionSetBuffer    uint8 = 3
	idlInstructionSetAuthority uint8 = 4
	idlInstructionClose        uint8 = 5
	idlInstructionResize       uint8 = 6

	idlHeaderSize    = 44
	idlMaxGrowth     = 60_000
	maxWriteChunk    = 600
	maxCreatePerTx   = 10_000
)

type idlJSON struct {
	Address string `json:"address"`
}

func idlAccountAddress(programID solana.PublicKey) (solana.PublicKey, error) {
	programSigner, _, err := solana.FindProgramAddress([][]byte{}, programID)
	if err != nil {
		return solana.PublicKey{}, err
	}
	return solana.CreateWithSeed(programSigner, "anchor:idl", programID)
}

func programSigner(programID solana.PublicKey) (solana.PublicKey, uint8, error) {
	return solana.FindProgramAddress([][]byte{}, programID)
}

func compressIDL(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func prepareIDLBytes(path string) ([]byte, solana.PublicKey, error) {
	raw, err := readFile(path)
	if err != nil {
		return nil, solana.PublicKey{}, err
	}

	var meta idlJSON
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, solana.PublicKey{}, fmt.Errorf("parse idl json: %w", err)
	}
	if meta.Address == "" {
		return nil, solana.PublicKey{}, fmt.Errorf("idl json missing \"address\" field")
	}
	programID, err := solana.PublicKeyFromBase58(meta.Address)
	if err != nil {
		return nil, solana.PublicKey{}, fmt.Errorf("invalid program address in idl: %w", err)
	}

	// Canonicalize JSON the same way Anchor re-serializes before compression.
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, solana.PublicKey{}, fmt.Errorf("parse idl json: %w", err)
	}
	canonical, err := json.Marshal(parsed)
	if err != nil {
		return nil, solana.PublicKey{}, fmt.Errorf("marshal idl json: %w", err)
	}

	compressed, err := compressIDL(canonical)
	if err != nil {
		return nil, solana.PublicKey{}, err
	}
	return compressed, programID, nil
}

func resolveProgramID(idlPath, programIDOverride string) (solana.PublicKey, error) {
	if programIDOverride != "" {
		return solana.PublicKeyFromBase58(programIDOverride)
	}
	_, programID, err := prepareIDLBytes(idlPath)
	return programID, err
}

func serializeIDLInstruction(ixType uint8, payload []byte) []byte {
	data := make([]byte, 0, 8+1+len(payload))
	data = append(data, idlIXTag...)
	data = append(data, ixType)
	data = append(data, payload...)
	return data
}

func serializeCreate(dataLen uint64) []byte {
	payload := make([]byte, 8)
	binary.LittleEndian.PutUint64(payload, dataLen)
	return serializeIDLInstruction(idlInstructionCreate, payload)
}

func serializeResize(dataLen uint64) []byte {
	payload := make([]byte, 8)
	binary.LittleEndian.PutUint64(payload, dataLen)
	return serializeIDLInstruction(idlInstructionResize, payload)
}

func serializeCreateBuffer() []byte {
	return serializeIDLInstruction(idlInstructionCreateBuffer, nil)
}

func serializeSetBuffer() []byte {
	return serializeIDLInstruction(idlInstructionSetBuffer, nil)
}

func serializeClose() []byte {
	return serializeIDLInstruction(idlInstructionClose, nil)
}

func serializeWrite(chunk []byte) []byte {
	payload := make([]byte, 4+len(chunk))
	binary.LittleEndian.PutUint32(payload[0:4], uint32(len(chunk)))
	copy(payload[4:], chunk)
	return serializeIDLInstruction(idlInstructionWrite, payload)
}

func idlDataLenForCreate(compressedLen int) (uint64, error) {
	if compressedLen > idlMaxGrowth {
		return 0, fmt.Errorf("idl is %d bytes compressed; anchor supports at most %d", compressedLen, idlMaxGrowth)
	}
	dataLen := uint64(compressedLen * 2)
	maxData := uint64(idlMaxGrowth - idlHeaderSize)
	if dataLen > maxData {
		dataLen = maxData
	}
	return dataLen, nil
}

func resizeInstructionCount(dataLen uint64) int {
	return int(dataLen / maxCreatePerTx)
}

func decompressIDLAccount(data []byte) ([]byte, error) {
	if len(data) < idlHeaderSize {
		return nil, fmt.Errorf("idl account too small (%d bytes)", len(data))
	}
	compressedLen := binary.LittleEndian.Uint32(data[40:44])
	if int(compressedLen)+idlHeaderSize > len(data) {
		return nil, fmt.Errorf("invalid idl data_len %d for account size %d", compressedLen, len(data))
	}
	compressed := data[idlHeaderSize : idlHeaderSize+compressedLen]
	r, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}
