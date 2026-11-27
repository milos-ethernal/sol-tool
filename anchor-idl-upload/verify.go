package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
)

// minVerifyBalanceLamports covers the otter-verify PDA rent (~0.003 SOL) plus fees.
const minVerifyBalanceLamports = 5_000_000

const keyPathPlaceholder = "<temp-keypair>"

// verifyStopGrace is how long solana-verify gets to stop its docker build after
// SIGTERM before it is killed; the temp keypair is removed after it exits either way.
const verifyStopGrace = 15 * time.Second

type verifyOptions struct {
	bin               string
	url               string
	programID         string
	repo              string
	commitHash        string
	libraryName       string
	arch              string
	mountPath         string
	computeUnitPrice  string
	remote            bool
	skipBuild         bool
	skipPrompt        bool
	allowNonAuthority bool
	dryRun            bool
	cargoArgs         []string
}

func (o verifyOptions) validate() error {
	var missing []string
	for name, v := range map[string]string{
		"-url": o.url, "-program-id": o.programID, "-repo": o.repo,
		"-commit-hash": o.commitHash, "-arch": o.arch,
	} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	if len(missing) > 0 {
		return fmt.Errorf("missing required flags: %s", strings.Join(missing, ", "))
	}
	if _, err := solana.PublicKeyFromBase58(o.programID); err != nil {
		return fmt.Errorf("invalid -program-id: %w", err)
	}
	switch o.arch {
	case "v0", "v1", "v2", "v3":
	default:
		return fmt.Errorf("invalid -arch %q (want v0, v1, v2 or v3)", o.arch)
	}
	if o.computeUnitPrice != "" {
		if _, err := strconv.ParseUint(o.computeUnitPrice, 10, 64); err != nil {
			return fmt.Errorf("invalid -compute-unit-price: %w", err)
		}
	}
	return nil
}

// buildVerifyArgs returns the solana-verify argv (without the binary) for keyPath.
func buildVerifyArgs(o verifyOptions, keyPath string) []string {
	args := []string{
		"verify-from-repo",
		"-u", o.url,
		"--program-id", o.programID,
		"--commit-hash", o.commitHash,
		"--arch", o.arch,
		"-k", keyPath,
	}
	if o.libraryName != "" {
		args = append(args, "--library-name", o.libraryName)
	}
	if o.mountPath != "" {
		args = append(args, "--mount-path", o.mountPath)
	}
	if o.computeUnitPrice != "" {
		args = append(args, "--compute-unit-price", o.computeUnitPrice)
	}
	if o.skipBuild {
		args = append(args, "--skip-build")
	}
	if o.skipPrompt {
		args = append(args, "-y")
	}
	args = append(args, o.repo)
	if len(o.cargoArgs) > 0 {
		args = append(append(args, "--"), o.cargoArgs...)
	}
	return args
}

// buildSubmitJobArgs queues the OtterSec remote rebuild for an uploaded verify PDA.
// solana-verify 0.4.15 rejects `verify-from-repo --remote`; this is its replacement.
func buildSubmitJobArgs(o verifyOptions, uploader solana.PublicKey) []string {
	return []string{
		"remote", "submit-job",
		"-u", o.url,
		"--program-id", o.programID,
		"--uploader", uploader.String(),
	}
}

func runCommand(ctx context.Context, bin string, args []string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = verifyStopGrace
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", bin, args[0], err)
	}
	return nil
}

func runVerify(argv []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	var (
		o         = verifyOptions{bin: "solana-verify"}
		keyPath   = fs.String("k", "", "upgrade authority keypair (JSON file)")
		keyConfig = fs.String("key-config", "", "secrets manager config (apex-bridge --key-config); replaces -k")
		keyName   = fs.String("key-name", defaultKeyName, "authority secret name in -key-config (read as other_<name>)")
	)
	fs.StringVar(&o.url, "url", "", "RPC URL (required)")
	fs.StringVar(&o.programID, "program-id", "", "program id to verify (required)")
	fs.StringVar(&o.repo, "repo", "", "public git repo URL (required)")
	fs.StringVar(&o.commitHash, "commit-hash", "", "commit the deployed .so was built from (required)")
	fs.StringVar(&o.arch, "arch", "", "SBPF arch the deployed .so was built with: v0..v3 (required; solana-verify would default to v0)")
	fs.StringVar(&o.libraryName, "library-name", "", "crate library name, e.g. skyline_program")
	fs.StringVar(&o.mountPath, "mount-path", "", "repo-relative path of the program workspace")
	fs.StringVar(&o.computeUnitPrice, "compute-unit-price", "", "priority fee in micro-lamports/CU (solana-verify default: 100000)")
	fs.BoolVar(&o.remote, "remote", false, "after the upload, queue the OtterSec rebuild (`solana-verify remote submit-job`)")
	fs.BoolVar(&o.skipBuild, "skip-build", false, "skip the docker rebuild, only upload the PDA")
	fs.BoolVar(&o.skipPrompt, "y", false, "do not ask before writing the PDA on chain")
	fs.BoolVar(&o.allowNonAuthority, "allow-non-authority", false, "sign with a key that is not the program upgrade authority")
	fs.BoolVar(&o.dryRun, "dry-run", false, "load the key, check the authority and print the command; run nothing")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: %s verify (-k <authority.json> | -key-config <config.json> [-key-name <name>]) \\\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "         -url <rpc> -program-id <id> -repo <url> -commit-hash <sha> -arch <v0..v3> [flags] [-- <cargo-build-sbf args>]\n\n")
		fmt.Fprintf(os.Stderr, "Runs `solana-verify verify-from-repo` signed by the upgrade authority. A key from\n")
		fmt.Fprintf(os.Stderr, "-key-config is written to a hidden 0600 file in the current directory only while\n")
		fmt.Fprintf(os.Stderr, "solana-verify runs, then overwritten and removed. -k is passed as is, no copy.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	o.cargoArgs = fs.Args()

	src := keySource{path: *keyPath, config: *keyConfig, name: *keyName}
	if err := src.validate(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	if err := o.validate(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}

	// SIGHUP too, so closing the terminal still removes the temp keypair.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	if err := verifyWithSigner(ctx, o, src); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func verifyWithSigner(ctx context.Context, o verifyOptions, src keySource) error {
	signer, err := loadSigner(src)
	if err != nil {
		return fmt.Errorf("signer %s: %w", src, err)
	}
	programID := solana.MustPublicKeyFromBase58(o.programID)

	client := rpc.New(o.url)
	authority, err := fetchUpgradeAuthority(ctx, client, programID)
	if err != nil {
		return err
	}
	fmt.Printf("program:           %s\n", programID)
	fmt.Printf("upgrade authority: %s\n", authority)
	fmt.Printf("signer:            %s\n", signer.PublicKey())
	if !authority.Equals(signer.PublicKey()) {
		if !o.allowNonAuthority {
			return errors.New("signer is not the upgrade authority; its PDA would not count as the official verification (use -allow-non-authority to sign anyway)")
		}
		fmt.Println("warning: signer is not the upgrade authority (-allow-non-authority)")
	}

	balance, err := client.GetBalance(ctx, signer.PublicKey(), rpc.CommitmentConfirmed)
	if err != nil {
		return fmt.Errorf("fetch signer balance: %w", err)
	}
	fmt.Printf("signer balance:    %.9f SOL\n", lamportsToSOL(balance.Value))
	if balance.Value < minVerifyBalanceLamports {
		fmt.Printf("warning: balance below %.3f SOL; the verify PDA rent and fees may not be covered\n",
			lamportsToSOL(minVerifyBalanceLamports))
	}

	fmt.Printf("\n%s %s\n", o.bin, strings.Join(buildVerifyArgs(o, keyPathPlaceholder), " "))
	if o.remote {
		fmt.Printf("%s %s\n", o.bin, strings.Join(buildSubmitJobArgs(o, signer.PublicKey()), " "))
	}
	fmt.Println()
	if o.dryRun {
		fmt.Println("dry run: solana-verify not started")
		return nil
	}

	if src.path != "" {
		// -k is already a solana-keygen file: hand it over, write no copy.
		if err := runCommand(ctx, o.bin, buildVerifyArgs(o, src.path)); err != nil {
			return err
		}
	} else {
		dir, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("working directory for temp keypair: %w", err)
		}
		if err := withTempKeypair(dir, signer, func(path string) error {
			return runCommand(ctx, o.bin, buildVerifyArgs(o, path))
		}); err != nil {
			return err
		}
	}
	if !o.remote {
		return nil
	}
	// submit-job reads the uploaded PDA on chain and needs no key.
	return runCommand(ctx, o.bin, buildSubmitJobArgs(o, signer.PublicKey()))
}

// withTempKeypair writes key in dir as a hidden solana-keygen file readable only by the
// owner, runs fn with its path, then overwrites and removes the file whatever fn returns.
func withTempKeypair(dir string, key solana.PrivateKey, fn func(path string) error) (err error) {
	f, err := os.CreateTemp(dir, ".sol-tool-verify-*.json")
	if err != nil {
		return fmt.Errorf("create temp keypair: %w", err)
	}
	path := f.Name()
	defer func() {
		if wipeErr := wipeFile(path); wipeErr != nil && err == nil {
			err = wipeErr
		}
	}()

	values := make([]int, len(key))
	for i, b := range key {
		values[i] = int(b)
	}
	content, err := json.Marshal(values)
	if err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return fmt.Errorf("chmod temp keypair: %w", err)
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		return fmt.Errorf("write temp keypair: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp keypair: %w", err)
	}
	return fn(path)
}

func wipeFile(path string) error {
	if st, err := os.Stat(path); err == nil {
		_ = os.WriteFile(path, make([]byte, st.Size()), 0o600)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove temp keypair %s: %w", path, err)
	}
	return nil
}
