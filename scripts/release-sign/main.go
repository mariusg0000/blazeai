// Command release-sign generates the release signing key and signs checksums.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: release-sign keygen <privkey-path> | sign <privkey-path> <file>")
	}
	switch args[0] {
	case "keygen":
		if len(args) != 2 {
			return fmt.Errorf("usage: release-sign keygen <privkey-path>")
		}
		return keygen(args[1])
	case "sign":
		if len(args) != 3 {
			return fmt.Errorf("usage: release-sign sign <privkey-path> <file>")
		}
		return sign(args[1], args[2])
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func keygen(path string) error {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("generate key: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create private key file: %w", err)
	}
	if _, err := f.WriteString(hex.EncodeToString(priv)); err != nil {
		f.Close()
		return fmt.Errorf("write private key: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write private key: %w", err)
	}
	fmt.Printf("public: %s\n", hex.EncodeToString(pub))
	return nil
}

func sign(keyPath, filePath string) error {
	keyData, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("read private key: %w", err)
	}
	privBytes, err := hex.DecodeString(strings.TrimSpace(string(keyData)))
	if err != nil {
		return fmt.Errorf("decode private key: %w", err)
	}
	if len(privBytes) != ed25519.PrivateKeySize {
		return fmt.Errorf("decode private key: invalid private key length %d", len(privBytes))
	}
	priv := ed25519.PrivateKey(privBytes)
	data, err := os.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf("read file to sign: %w", err)
	}
	sig := ed25519.Sign(priv, data)
	if err := os.WriteFile(filePath+".sig", []byte(hex.EncodeToString(sig)), 0644); err != nil {
		return fmt.Errorf("write signature: %w", err)
	}
	return nil
}
