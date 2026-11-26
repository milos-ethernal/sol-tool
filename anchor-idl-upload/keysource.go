package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Ethernal-Tech/cardano-infrastructure/secrets"
	secretshelper "github.com/Ethernal-Tech/cardano-infrastructure/secrets/helper"
	"github.com/gagliardetto/solana-go"
)

// defaultKeyName is the apex-bridge Solana admin secret (stored as "other_solana_admin").
const defaultKeyName = "solana_admin"

// keySource says where a signer comes from: a solana-keygen JSON file (path), or a
// secret named name in the secrets manager described by config (the same --key-config
// file apex-bridge uses: aws-ssm, gcp-ssm, hashicorp-vault or local).
type keySource struct {
	path   string
	config string
	name   string
}

func (ks keySource) validate() error {
	switch {
	case ks.path != "" && ks.config != "":
		return errors.New("use either a keypair file (-k) or -key-config, not both")
	case ks.path == "" && ks.config == "":
		return errors.New("a keypair file (-k) or -key-config is required")
	case ks.config != "" && ks.name == "":
		return errors.New("-key-name must not be empty with -key-config")
	}
	return nil
}

func (ks keySource) String() string {
	if ks.path != "" {
		return ks.path
	}
	return fmt.Sprintf("%s (secret %s%s)", ks.config, secrets.OtherKeyLocalPrefix, ks.name)
}

func loadSigner(ks keySource) (solana.PrivateKey, error) {
	if err := ks.validate(); err != nil {
		return nil, err
	}
	if ks.path != "" {
		return loadKeypair(ks.path)
	}

	cfg, err := secrets.ReadConfig(ks.config)
	if err != nil {
		return nil, fmt.Errorf("read key config %s: %w", ks.config, err)
	}
	mngr, err := secretshelper.CreateSecretsManager(cfg)
	if err != nil {
		return nil, fmt.Errorf("create secrets manager: %w", err)
	}
	secretName := secrets.OtherKeyLocalPrefix + ks.name
	raw, err := mngr.GetSecret(secretName)
	if err != nil {
		return nil, fmt.Errorf("load secret %s: %w", secretName, err)
	}
	key, err := decodeSecretKey(raw)
	if err != nil {
		return nil, fmt.Errorf("decode secret %s: %w", secretName, err)
	}
	return key, nil
}

// decodeSecretKey accepts every encoding apex-bridge reads (solana/wallet.go
// decodeSolanaPrivateKeySecret): a JSON string with the base64 key (what
// `apex-bridge wallet-create` stores), a solana-keygen int array, base58 or base64.
func decodeSecretKey(data []byte) (solana.PrivateKey, error) {
	s := strings.TrimSpace(string(data))
	if s == "" {
		return nil, errors.New("empty solana private key")
	}

	if strings.HasPrefix(s, "\"") {
		var inner string
		if err := json.Unmarshal([]byte(s), &inner); err != nil {
			return nil, fmt.Errorf("invalid json string: %w", err)
		}
		return decodeSecretKey([]byte(inner))
	}

	if strings.HasPrefix(s, "[") {
		var values []int
		if err := json.Unmarshal([]byte(s), &values); err != nil {
			return nil, fmt.Errorf("invalid keypair json array: %w", err)
		}
		raw := make([]byte, len(values))
		for i, v := range values {
			if v < 0 || v > 255 {
				return nil, fmt.Errorf("keypair byte %d out of range: %d", i, v)
			}
			raw[i] = byte(v)
		}
		return checkKey(raw)
	}

	if key, err := solana.PrivateKeyFromBase58(s); err == nil {
		if checked, err := checkKey(key); err == nil {
			return checked, nil
		}
	}

	if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
		return checkKey(raw)
	}

	return nil, errors.New("unrecognised private key encoding (want json string, int array, base58 or base64)")
}

// checkKey requires a 64-byte ed25519 key whose second half is the public key of its seed.
func checkKey(raw []byte) (solana.PrivateKey, error) {
	if len(raw) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("expected %d-byte keypair, got %d bytes", ed25519.PrivateKeySize, len(raw))
	}
	derived := ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize])
	if !bytes.Equal(derived[ed25519.SeedSize:], raw[ed25519.SeedSize:]) {
		return nil, errors.New("public key half does not match the private seed")
	}
	return solana.PrivateKey(raw), nil
}
