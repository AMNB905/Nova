// Command amrelease creates developer signing keys and versioned release bundles.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"ammusic/internal/release"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: amrelease keygen|sign [flags]")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "keygen":
		dir := fs.String("dir", "", "new private key directory (parent must exist)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *dir == "" || fs.NArg() != 0 {
			return errors.New("usage: amrelease keygen -dir NEW_DIRECTORY")
		}
		return release.GenerateKeys(*dir)
	case "sign":
		key := fs.String("key", "", "developer PKCS#8 Ed25519 PEM file")
		version := fs.String("version", "", "release version")
		exe := fs.String("exe", "dist/ammusic.exe", "local Windows/amd64 build output")
		out := fs.String("out", "dist/releases", "publication root")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *key == "" || *exe == "" || *out == "" || !release.ValidVersion(*version) || fs.NArg() != 0 {
			return errors.New("usage: amrelease sign -key PRIVATE_PEM -version VERSION [-exe FILE] [-out DIRECTORY]")
		}
		return release.Sign(*key, *out, *version, *exe)
	default:
		return errors.New("usage: amrelease keygen|sign [flags]")
	}
}
