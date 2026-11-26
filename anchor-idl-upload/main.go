package main

import (
	"context"
	"flag"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "verify" {
		os.Exit(runVerify(os.Args[2:]))
	}

	var (
		authorityPath   = flag.String("k", "", "authority keypair (JSON file); becomes the idl authority on init")
		feePayerPath    = flag.String("p", "", "fee payer keypair (JSON file); defaults to the authority")
		keyConfig       = flag.String("key-config", "", "secrets manager config (apex-bridge --key-config: aws-ssm, gcp-ssm, hashicorp-vault, local); replaces -k")
		keyName         = flag.String("key-name", defaultKeyName, "authority secret name in -key-config (read as other_<name>)")
		feePayerKeyName = flag.String("fee-payer-key-name", "", "fee payer secret name in -key-config; defaults to the authority")
		rpcURL          = flag.String("url", "https://api.devnet.solana.com", "RPC URL")
		programID       = flag.String("program", "", "program id (required for -security)")
		estimate        = flag.Bool("estimate", false, "print SOL required on upgrade authority and exit (legacy idl only)")
		closeIDL        = flag.Bool("close", false, "close the on-chain legacy anchor idl account")
		security        = flag.Bool("security", false, "upload security.json via program-metadata (seed: security)")
	)
	flag.StringVar(programID, "program-id", "", "alias for -program")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage:\n")
		fmt.Fprintf(os.Stderr, "  %s -k <authority.json> [-p <fee-payer.json>] -url <rpc> <idl.json>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -estimate -k <authority.json> -url <rpc> <idl.json>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -close -k <authority.json> [-p <fee-payer.json>] -url <rpc> <idl.json>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -security -program <program-id> -k <authority.json> [-p <fee-payer.json>] -url <rpc> <security.json>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s verify -h    publish a solana-verify build verification\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "\nevery -k <authority.json> can be replaced by -key-config <config.json> [-key-name <name>]\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	authoritySrc := keySource{path: *authorityPath, config: *keyConfig, name: *keyName}
	if err := authoritySrc.validate(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		flag.Usage()
		os.Exit(2)
	}
	feePayerSrc := keySource{path: *feePayerPath}
	if *feePayerKeyName != "" {
		if *keyConfig == "" || *feePayerPath != "" {
			fmt.Fprintln(os.Stderr, "error: -fee-payer-key-name needs -key-config and excludes -p")
			os.Exit(2)
		}
		feePayerSrc = keySource{config: *keyConfig, name: *feePayerKeyName}
	}
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}

	uploader, err := newUploader(*rpcURL, authoritySrc, feePayerSrc)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	ctx := context.Background()
	filePath := flag.Arg(0)

	if *security {
		if *programID == "" {
			fmt.Fprintln(os.Stderr, "error: -program is required with -security")
			os.Exit(2)
		}
		if err := uploader.uploadSecurity(ctx, filePath, *programID); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *closeIDL {
		if err := uploader.closeIDL(ctx, filePath, *programID); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *estimate {
		est, err := uploader.estimate(ctx, filePath, *programID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		printEstimate(est)
		return
	}

	if err := uploader.upload(ctx, filePath, *programID); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
