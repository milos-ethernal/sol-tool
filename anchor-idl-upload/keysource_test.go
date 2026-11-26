package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ethernal-Tech/cardano-infrastructure/secrets"
	secretshelper "github.com/Ethernal-Tech/cardano-infrastructure/secrets/helper"
	"github.com/gagliardetto/solana-go"
)

func newTestKey(t *testing.T) solana.PrivateKey {
	t.Helper()
	key, err := solana.NewRandomPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func intArrayJSON(key solana.PrivateKey) string {
	values := make([]int, len(key))
	for i, b := range key {
		values[i] = int(b)
	}
	out, _ := json.Marshal(values)
	return string(out)
}

func TestDecodeSecretKeyEncodings(t *testing.T) {
	key := newTestKey(t)
	apexBridgeStored, err := json.Marshal(key) // what apex-bridge wallet-create writes
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"apex-bridge json string": string(apexBridgeStored),
		"keygen int array":        intArrayJSON(key),
		"base58":                  key.String(),
		"base64":                  base64.StdEncoding.EncodeToString(key),
		"base58 with whitespace":  "  " + key.String() + "\n",
		"quoted base58":           `"` + key.String() + `"`,
	}
	for name, in := range cases {
		got, err := decodeSecretKey([]byte(in))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !got.PublicKey().Equals(key.PublicKey()) {
			t.Errorf("%s: got %s want %s", name, got.PublicKey(), key.PublicKey())
		}
	}
}

func TestDecodeSecretKeyRejects(t *testing.T) {
	key := newTestKey(t)
	tampered := append(solana.PrivateKey(nil), key...)
	tampered[40] ^= 0xff
	cases := map[string]string{
		"empty":         "",
		"short array":   "[1,2,3]",
		"byte overflow": "[" + strings.Repeat("256,", 63) + "256]",
		"bad pubkey":    intArrayJSON(tampered),
		"garbage":       "not a key!",
		"short base64":  base64.StdEncoding.EncodeToString([]byte("short")),
		"broken json":   `"abc`,
	}
	for name, in := range cases {
		if _, err := decodeSecretKey([]byte(in)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestKeySourceValidate(t *testing.T) {
	cases := []struct {
		name string
		ks   keySource
		ok   bool
	}{
		{"path only", keySource{path: "a.json"}, true},
		{"config only", keySource{config: "c.json", name: "solana_admin"}, true},
		{"both", keySource{path: "a.json", config: "c.json", name: "x"}, false},
		{"neither", keySource{}, false},
		{"config without name", keySource{config: "c.json"}, false},
	}
	for _, tc := range cases {
		if err := tc.ks.validate(); (err == nil) != tc.ok {
			t.Errorf("%s: err=%v want ok=%v", tc.name, err, tc.ok)
		}
	}
}

// writeLocalKeyConfig stores key under other_<name> in a "local" secrets manager and
// returns the --key-config path, exercising the same code path as aws-ssm.
func writeLocalKeyConfig(t *testing.T, name string, key solana.PrivateKey) string {
	t.Helper()
	dir := t.TempDir()
	cfg := &secrets.SecretsManagerConfig{Type: secrets.Local, Path: filepath.Join(dir, "store")}
	mngr, err := secretshelper.CreateSecretsManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := mngr.SetSecret(secrets.OtherKeyLocalPrefix+name, stored); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "key-config.json")
	if err := cfg.WriteConfig(cfgPath); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func TestLoadSignerFromKeyConfig(t *testing.T) {
	key := newTestKey(t)
	cfgPath := writeLocalKeyConfig(t, defaultKeyName, key)

	got, err := loadSigner(keySource{config: cfgPath, name: defaultKeyName})
	if err != nil {
		t.Fatal(err)
	}
	if !got.PublicKey().Equals(key.PublicKey()) {
		t.Fatalf("got %s want %s", got.PublicKey(), key.PublicKey())
	}

	if _, err := loadSigner(keySource{config: cfgPath, name: "missing"}); err == nil {
		t.Fatal("expected error for missing secret")
	}
}

func TestLoadSignerFromPath(t *testing.T) {
	key := newTestKey(t)
	path := filepath.Join(t.TempDir(), "id.json")
	if err := os.WriteFile(path, []byte(intArrayJSON(key)), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := loadSigner(keySource{path: path})
	if err != nil {
		t.Fatal(err)
	}
	if !got.PublicKey().Equals(key.PublicKey()) {
		t.Fatalf("got %s want %s", got.PublicKey(), key.PublicKey())
	}
}

func TestNewUploaderFeePayerDefaultsToAuthority(t *testing.T) {
	authority, payer := newTestKey(t), newTestKey(t)
	cfgPath := writeLocalKeyConfig(t, defaultKeyName, authority)

	u, err := newUploader("http://127.0.0.1:1", keySource{config: cfgPath, name: defaultKeyName}, keySource{})
	if err != nil {
		t.Fatal(err)
	}
	if !u.feePayer.PublicKey().Equals(authority.PublicKey()) {
		t.Fatalf("fee payer %s, want authority %s", u.feePayer.PublicKey(), authority.PublicKey())
	}

	payerPath := filepath.Join(t.TempDir(), "payer.json")
	if err := os.WriteFile(payerPath, []byte(intArrayJSON(payer)), 0o600); err != nil {
		t.Fatal(err)
	}
	u, err = newUploader("http://127.0.0.1:1", keySource{config: cfgPath, name: defaultKeyName}, keySource{path: payerPath})
	if err != nil {
		t.Fatal(err)
	}
	if !u.feePayer.PublicKey().Equals(payer.PublicKey()) || !u.authority.PublicKey().Equals(authority.PublicKey()) {
		t.Fatalf("authority %s payer %s", u.authority.PublicKey(), u.feePayer.PublicKey())
	}
}
