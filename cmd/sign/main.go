// Command sign generates GOWA protocol 1 Ed25519 manifests (.json) and raw signatures (.sig).
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strings"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
)

const (
	maxBinary   = 32 << 20
	maxManifest = 4096
)

var versionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

type manifest struct {
	Version  string `json:"version"`
	Protocol int    `json:"protocol"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	SHA256   string `json:"sha256"`
}

func main() {
	if err := runSign(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "sign: %v\n", err)
		os.Exit(1)
	}
}

func runSign(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	keyPath := fs.String("key", "", "path to base64 Ed25519 seed file")
	binPath := fs.String("bin", "", "path to worker executable")
	version := fs.String("version", "", "semantic version X.Y.Z")
	goos := fs.String("os", runtime.GOOS, "target GOOS")
	goarch := fs.String("arch", runtime.GOARCH, "target GOARCH")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *keyPath == "" || *binPath == "" || !versionRE.MatchString(*version) {
		return errors.New("requires -key <path> -bin <path> -version <X.Y.Z>")
	}
	priv, err := loadSeedKey(*keyPath)
	if err != nil {
		return err
	}
	bin, err := readBounded(*binPath, maxBinary)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(bin)
	data, err := json.Marshal(manifest{
		Version:  *version,
		Protocol: wire.Protocol,
		OS:       *goos,
		Arch:     *goarch,
		SHA256:   hex.EncodeToString(sum[:]),
	})
	if err != nil {
		return err
	}
	if len(data) > maxManifest {
		return errors.New("manifest exceeds 4096 bytes")
	}
	sig := ed25519.Sign(priv, data)
	if err := os.WriteFile(*binPath+".json", data, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(*binPath+".sig", sig, 0o644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "signed %s (%s %s/%s sha256=%s)\n", *binPath, *version, *goos, *goarch, hex.EncodeToString(sum[:]))
	return err
}

func loadSeedKey(path string) (ed25519.PrivateKey, error) {
	raw, err := readBounded(path, 256)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, fmt.Errorf("decode key: %w", err)
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("invalid seed length %d (want %d)", len(seed), ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func readBounded(path string, max int64) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > max {
		return nil, fmt.Errorf("invalid file %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data := make([]byte, st.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, err
	}
	return data, nil
}
