package main

import (
	"flag"
	"fmt"
	"log"
	"path/filepath"
	"time"
)

// resolveTokensPath returns the --tokens-file value, falling back to
// <data-dir>/tokens.json when unset.
func resolveTokensPath(tokensFile, dataDirFlag string) string {
	if tokensFile != "" {
		return tokensFile
	}
	return filepath.Join(resolveDataDir(dataDirFlag), tokensFilename)
}

// runTokenIssue implements `token issue`.
func runTokenIssue(path, label, workspace string) {
	id, plaintext, err := issueToken(path, label, workspace)
	if err != nil {
		log.Fatalf("token issue: %v", err)
	}
	fmt.Printf("token %s issued (label %q, workspace %q)\n", id, label, workspace)
	fmt.Printf("  %s\n", plaintext)
	fmt.Println("Store it now — it is shown only once and only its hash is kept.")
}

// runTokenList implements `token list`.
func runTokenList(path string) {
	recs, err := sortedRecords(path)
	if err != nil {
		log.Fatalf("token list: %v", err)
	}
	if len(recs) == 0 {
		fmt.Println("no tokens issued")
		return
	}
	for _, r := range recs {
		ws := r.Workspace
		if ws == "" {
			ws = "-"
		}
		fmt.Printf("%s\t%s\t%s\t%s\n", r.ID, time.Unix(r.Created, 0).Format(time.RFC3339), ws, r.Label)
	}
}

// runTokenRevoke implements `token revoke`.
func runTokenRevoke(fs *flag.FlagSet, path string) {
	if len(fs.Args()) == 0 {
		log.Fatal("token revoke: want a token id")
	}
	id := fs.Args()[0]
	ok, err := revokeToken(path, id)
	if err != nil {
		log.Fatalf("token revoke: %v", err)
	}
	if !ok {
		log.Fatalf("token revoke: no token with id %q", id)
	}
	fmt.Printf("token %s revoked; the peer's next frame will be closed with %d\n", id, 4401)
}

// runToken implements `token issue|list|revoke`, operating directly on the
// hashed tokens file (no running relay required).
func runToken(args []string) {
	if len(args) == 0 {
		log.Fatal("token: want a subcommand (issue|list|revoke)")
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("irrlichtrelay token "+sub, flag.ExitOnError)
	tokensFile := fs.String(tokensFileFlag, "", "path to the tokens file (default: <data-dir>/tokens.json)")
	dataDirFlag := fs.String(dataDirFlagName, "", "state directory for the tokens file (default: $IRRLICHT_HOME or ~/.local/share/irrlicht)")
	label := fs.String("label", "", "human label for the issued token (issue only)")
	workspace := fs.String("workspace", "", "tenant workspace the issued token is scoped to (issue only; empty = default single-tenant workspace)")
	_ = fs.Parse(rest)

	path := resolveTokensPath(*tokensFile, *dataDirFlag)

	switch sub {
	case "issue":
		runTokenIssue(path, *label, *workspace)
	case "list":
		runTokenList(path)
	case "revoke":
		runTokenRevoke(fs, path)
	default:
		log.Fatalf("token: unknown subcommand %q (want issue|list|revoke)", sub)
	}
}
