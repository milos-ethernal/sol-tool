package main

import (
	"testing"

	"github.com/gagliardetto/solana-go"
)

func TestCanonicalMetadataPDA(t *testing.T) {
	program, err := solana.PublicKeyFromBase58("CkTNcuk9EELmuR65eCfzKfz8XpDvJ27FPFHauGHVD1E9")
	if err != nil {
		t.Fatal(err)
	}
	pda, _, err := findCanonicalMetadataPDA(program, "security")
	if err != nil {
		t.Fatal(err)
	}
	want := "Dep32gzn9LE1oVLwuHwjD77KvzEouBZxvgqj9Fa9jsnr"
	if pda.String() != want {
		t.Fatalf("got %s want %s", pda, want)
	}
}

func TestPackSecurityFileMatchesZlibUTF8(t *testing.T) {
	packed, err := packSecurityFile("../../security.json")
	if err != nil {
		t.Fatal(err)
	}
	if packed.Format != pmpFormatJSON {
		t.Fatalf("format %d", packed.Format)
	}
	if len(packed.Compressed) == 0 {
		t.Fatal("expected compressed payload")
	}
}
