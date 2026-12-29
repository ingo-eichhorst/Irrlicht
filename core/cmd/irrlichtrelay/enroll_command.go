package main

import (
	"flag"
	"fmt"
	"log"
)

// runEnroll implements `enroll new`, operating directly on the file-backed
// enrollment code store — no running relay required, mirroring how
// runToken's `token issue` operates directly on the tokens file.
func runEnroll(args []string) {
	if len(args) == 0 {
		log.Fatal("enroll: want a subcommand (new)")
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("irrlichtrelay enroll "+sub, flag.ExitOnError)
	dataDirFlag := fs.String(dataDirFlagName, "", "state directory for the enrollment code store (default: $IRRLICHT_HOME or ~/.local/share/irrlicht)")
	label := fs.String("label", "", "human label for the desktop being enrolled (new only)")
	workspace := fs.String("workspace", "", "tenant workspace the enrolled desktop's token is scoped to (new only; empty = default single-tenant workspace)")
	publicURL := fs.String("public-url", "", "phone-reachable HTTPS origin the printed enrollment URL is built from (for example https://relay.example.com); matches the serving relay's --public-url")
	_ = fs.Parse(rest)

	ddir := resolveDataDir(*dataDirFlag)

	switch sub {
	case "new":
		runEnrollNew(ddir, *label, *workspace, *publicURL)
	default:
		log.Fatalf("enroll: unknown subcommand %q (want new)", sub)
	}
}

// runEnrollNew mints an enrollment code with no relay running and prints
// the URL a desktop pastes into its enrollment field. With no --public-url
// it prints the bare code plus enrollment's own reason (not pairing's QR
// text — there is no QR anywhere on this path) — it does not fail: the
// code is minted and usable by hand either way.
func runEnrollNew(dataDir, label, workspace, publicURL string) {
	mgr := newEnrollManager(dataDir, nil)
	code, ttl, err := mgr.Mint(workspace, label)
	if err != nil {
		log.Fatalf("enroll new: %v", err)
	}
	handoff := resolvePairingHandoff(publicURL)
	if url := handoff.enrollURL(code); url != "" {
		fmt.Println(url)
	} else {
		fmt.Println(code)
		fmt.Println(enrollUnavailableReason(handoff))
	}
	fmt.Printf("Expires in %s. Paste it into the desktop app's enrollment field — it works once.\n", ttl)
}
