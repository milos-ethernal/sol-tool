package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func baseVerifyOptions() verifyOptions {
	return verifyOptions{
		url:         "https://api.mainnet-beta.solana.com",
		programID:   "EBYJcQoZNVqQfeettZDF5JCamRerDnWBiPmWWitqwbMz",
		repo:        "https://github.com/example/repo",
		commitHash:  "abc123",
		arch:        "v3",
		libraryName: "skyline_program",
	}
}

func TestBuildVerifyArgs(t *testing.T) {
	head := []string{
		"verify-from-repo",
		"-u", "https://api.mainnet-beta.solana.com",
		"--program-id", "EBYJcQoZNVqQfeettZDF5JCamRerDnWBiPmWWitqwbMz",
		"--commit-hash", "abc123",
		"--arch", "v3",
		"-k", "/dev/shm/key.json",
		"--library-name", "skyline_program",
	}
	cases := []struct {
		name string
		mod  func(*verifyOptions)
		tail []string
	}{
		{"minimal", func(*verifyOptions) {}, []string{"https://github.com/example/repo"}},
		{"all flags", func(o *verifyOptions) {
			o.mountPath, o.computeUnitPrice = "programs", "0"
			o.remote, o.skipBuild, o.skipPrompt = true, true, true
		}, []string{"--mount-path", "programs", "--compute-unit-price", "0",
			"--skip-build", "-y", "https://github.com/example/repo"}},
		{"cargo passthrough", func(o *verifyOptions) { o.cargoArgs = []string{"--features", "x"} },
			[]string{"https://github.com/example/repo", "--", "--features", "x"}},
	}
	for _, tc := range cases {
		o := baseVerifyOptions()
		tc.mod(&o)
		got := buildVerifyArgs(o, "/dev/shm/key.json")
		want := append(append([]string{}, head...), tc.tail...)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got  %q\n want %q", tc.name, got, want)
		}
	}
}

// solana-verify 0.4.15 aborts verify-from-repo when --remote is passed.
func TestBuildVerifyArgsNeverPassesRemote(t *testing.T) {
	o := baseVerifyOptions()
	o.remote = true
	for _, a := range buildVerifyArgs(o, "/dev/shm/key.json") {
		if a == "--remote" {
			t.Fatal("verify-from-repo args contain deprecated --remote")
		}
	}
}

func TestBuildSubmitJobArgs(t *testing.T) {
	uploader := newTestKey(t).PublicKey()
	got := buildSubmitJobArgs(baseVerifyOptions(), uploader)
	want := []string{
		"remote", "submit-job",
		"-u", "https://api.mainnet-beta.solana.com",
		"--program-id", "EBYJcQoZNVqQfeettZDF5JCamRerDnWBiPmWWitqwbMz",
		"--uploader", uploader.String(),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestVerifyOptionsValidate(t *testing.T) {
	if err := baseVerifyOptions().validate(); err != nil {
		t.Fatalf("base options: %v", err)
	}
	cases := map[string]func(*verifyOptions){
		"no arch":        func(o *verifyOptions) { o.arch = "" },
		"bad arch":       func(o *verifyOptions) { o.arch = "v9" },
		"no commit":      func(o *verifyOptions) { o.commitHash = "" },
		"no url":         func(o *verifyOptions) { o.url = "" },
		"no repo":        func(o *verifyOptions) { o.repo = "" },
		"bad program id": func(o *verifyOptions) { o.programID = "nope" },
		"bad price":      func(o *verifyOptions) { o.computeUnitPrice = "-1" },
	}
	for name, mod := range cases {
		o := baseVerifyOptions()
		mod(&o)
		if err := o.validate(); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestWithTempKeypairWritesAndRemoves(t *testing.T) {
	key := newTestKey(t)
	var seen string
	fnErr := errors.New("solana-verify failed")

	dir := t.TempDir()

	err := withTempKeypair(dir, key, func(path string) error {
		seen = path
		if filepath.Dir(path) != dir {
			t.Errorf("temp keypair in %s, want %s", filepath.Dir(path), dir)
		}
		if !strings.HasPrefix(filepath.Base(path), ".sol-tool-verify-") {
			t.Errorf("temp keypair %s is not a hidden .sol-tool-verify-* file", filepath.Base(path))
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatalf("temp keypair missing during run: %v", err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("perm %o, want 600", st.Mode().Perm())
		}
		got, err := loadKeypair(path)
		if err != nil {
			t.Fatalf("temp keypair not a solana-keygen file: %v", err)
		}
		if !got.PublicKey().Equals(key.PublicKey()) {
			t.Errorf("temp keypair holds %s want %s", got.PublicKey(), key.PublicKey())
		}
		return fnErr
	})
	if !errors.Is(err, fnErr) {
		t.Fatalf("err = %v, want %v", err, fnErr)
	}
	if _, statErr := os.Stat(seen); !os.IsNotExist(statErr) {
		t.Fatalf("temp keypair %s still exists after run (stat err %v)", seen, statErr)
	}
}

// A real child process reads the keypair; the directory must be empty as soon as it
// exits, whether it succeeded or failed.
func TestWithTempKeypairRemovedRightAfterCommand(t *testing.T) {
	key := newTestKey(t)
	for _, tc := range []struct {
		name    string
		bin     string
		wantErr bool
	}{
		{"command succeeds", "test", false},
		{"command fails", "false", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			err := withTempKeypair(dir, key, func(path string) error {
				// `test -s path` exits 0 only if the child can see a non-empty file.
				return runCommand(context.Background(), tc.bin, []string{"-s", path})
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			entries, readErr := os.ReadDir(dir)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("%d file(s) left in %s after the command: %s", len(entries), dir, entries[0].Name())
			}
		})
	}
}
