// marketsign is an offline release helper for the static NexPanel market.
// It signs canonical JSON documents and plugin package digest descriptors with
// an Ed25519 key supplied from a protected file or environment variable. It is
// never shipped to target hosts and never generates or stores keys itself.
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/market/signature"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "sign-doc":
		err = signDoc(os.Args[2:])
	case "sign-package":
		err = signPackage(os.Args[2:])
	case "sign-update":
		err = signUpdate(os.Args[2:])
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "marketsign: "+err.Error())
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "Usage:")
	fmt.Fprintln(os.Stderr, "  marketsign sign-doc <file.json> --key FILE --out FILE.sig")
	fmt.Fprintln(os.Stderr, "  marketsign sign-package <artifact.nxp> --id ID --version V --key FILE --out FILE.sig")
	fmt.Fprintln(os.Stderr, "  marketsign sign-update --version V --channel stable --os linux --arch amd64 --size N --sha HEX --key FILE --out FILE.sig")
}

func signUpdate(args []string) error {
	fs := flag.NewFlagSet("sign-update", flag.ContinueOnError)
	version := fs.String("version", "", "release version")
	channel := fs.String("channel", "stable", "release channel")
	osName := fs.String("os", "", "artifact OS (linux/windows)")
	arch := fs.String("arch", "", "artifact arch (amd64/arm64)")
	size := fs.Int64("size", 0, "artifact size in bytes")
	sha := fs.String("sha", "", "artifact sha256 hex")
	keyPath := fs.String("key", "", "Ed25519 private key file")
	out := fs.String("out", "", "signature output file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *version == "" || *osName == "" || *arch == "" || *size <= 0 || *sha == "" || *keyPath == "" || *out == "" {
		return errors.New("sign-update requires version, os, arch, size, sha, key and out")
	}
	canonical, err := signature.CanonicalJSON(map[string]any{
		"version": *version, "channel": *channel, "os": *osName, "arch": *arch,
		"size_bytes": *size, "sha256": *sha,
	})
	if err != nil {
		return err
	}
	priv, err := loadKey(*keyPath)
	if err != nil {
		return err
	}
	sig := signature.Sign(canonical, priv)
	if sig == nil {
		return errors.New("signing failed")
	}
	if err := os.WriteFile(*out, []byte(signature.EncodeSignature(sig)+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Fprintln(os.Stdout, signature.EncodeSignature(sig))
	return nil
}

func signDoc(args []string) error {
	fs := flag.NewFlagSet("sign-doc", flag.ContinueOnError)
	keyPath := fs.String("key", "", "Ed25519 private key file (PKCS#8 PEM or base64 raw seed)")
	out := fs.String("out", "", "signature output file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || *keyPath == "" || *out == "" {
		return errors.New("sign-doc requires <file.json> --key FILE --out FILE")
	}
	raw, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	canonical, err := signature.CanonicalJSON(raw)
	if err != nil {
		return err
	}
	priv, err := loadKey(*keyPath)
	if err != nil {
		return err
	}
	sig := signature.Sign(canonical, priv)
	if sig == nil {
		return errors.New("signing failed")
	}
	if err := os.WriteFile(*out, []byte(signature.EncodeSignature(sig)+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "signed %s -> %s\n", fs.Arg(0), *out)
	return nil
}

func signPackage(args []string) error {
	fs := flag.NewFlagSet("sign-package", flag.ContinueOnError)
	id := fs.String("id", "", "plugin id")
	version := fs.String("version", "", "plugin version")
	keyPath := fs.String("key", "", "Ed25519 private key file")
	out := fs.String("out", "", "signature output file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || *id == "" || *version == "" || *keyPath == "" || *out == "" {
		return errors.New("sign-package requires <artifact> --id ID --version V --key FILE --out FILE")
	}
	artifact, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	sum := sha256.Sum256(artifact)
	canonical, err := signature.CanonicalJSON(map[string]any{
		"id": *id, "version": *version, "sha256": hex.EncodeToString(sum[:]),
	})
	if err != nil {
		return err
	}
	priv, err := loadKey(*keyPath)
	if err != nil {
		return err
	}
	sig := signature.Sign(canonical, priv)
	if sig == nil {
		return errors.New("signing failed")
	}
	if err := os.WriteFile(*out, []byte(signature.EncodeSignature(sig)+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "signed package %s %s -> %s\n", *id, *version, *out)
	return nil
}

func loadKey(path string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if block, _ := pem.Decode(raw); block != nil {
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		priv, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("key is not Ed25519")
		}
		return priv, nil
	}
	trimmed := strings.TrimSpace(string(raw))
	data := []byte(trimmed)
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil {
		data = decoded
	}
	switch len(data) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(data), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(append([]byte(nil), data...)), nil
	default:
		return nil, fmt.Errorf("unsupported Ed25519 key encoding (%d bytes)", len(data))
	}
}

var _ = json.Valid
