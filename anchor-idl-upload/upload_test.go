package main

import "testing"

func TestChooseIDLMode(t *testing.T) {
	newIDL := []byte("new-idl-compressed-bytes")
	cases := []struct {
		name    string
		onchain []byte
		want    idlMode
	}{
		{"identical", newIDL, idlModeUpToDate},
		{"empty account", nil, idlModeResume},
		{"partial prefix", newIDL[:7], idlModeResume},
		// The 11-23 devnet bug: an older, shorter idl was treated as a partial upload.
		{"older shorter idl", []byte("old-idl"), idlModeUpgrade},
		{"older longer idl", []byte("old-idl-compressed-bytes-longer"), idlModeUpgrade},
		{"same length different", []byte("xxx-idl-compressed-bytes"), idlModeUpgrade},
		{"corrupted append", append([]byte("old-idl"), newIDL[7:]...), idlModeUpgrade},
	}
	for _, tc := range cases {
		if got := chooseIDLMode(tc.onchain, newIDL); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}
