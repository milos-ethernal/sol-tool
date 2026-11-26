package main

import (
	"context"
	"flag"
	"fmt"
	"os"
)

func main() {
	var (
		authorityPath = flag.String("k", "", "authority keypair (JSON file); becomes the idl authority on init")
		feePayerPath  = flag.String("p", "", "fee payer keypair (JSON file); defaults to -k")
		rpcURL        = flag.String("url", "https://api.devnet.solana.com", "RPC URL")
		programID     = flag.String("program", "", "program id (required for -security)")
		estimate      = flag.Bool("estimate", false, "print SOL required on upgrade authority and exit (legacy idl only)")
		closeIDL      = flag.Bool("close", false, "close the on-chain legacy anchor idl account")
		security      = flag.Bool("security", false, "upload security.json via program-metadata (seed: security)")
	)
	flag.StringVar(programID, "program-id", "", "alias for -program")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage:\n")
		fmt.Fprintf(os.Stderr, "  %s -k <authority.json> [-p <fee-payer.json>] -url <rpc> <idl.json>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -estimate -k <authority.json> -url <rpc> <idl.json>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -close -k <authority.json> [-p <fee-payer.json>] -url <rpc> <idl.json>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -security -program <program-id> -k <authority.json> [-p <fee-payer.json>] -url <rpc> <security.json>\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()

	if *authorityPath == "" {
		fmt.Fprintln(os.Stderr, "error: -k (upgrade authority keypair) is required")
		flag.Usage()
		os.Exit(2)
	}
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}

	uploader, err := newUploader(*rpcURL, *authorityPath, *feePayerPath)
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
