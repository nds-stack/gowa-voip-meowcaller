package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
)

func TestRunSignRoundTrip(t *testing.T) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("keygen: %v", err)
	}
	keyPath := filepath.Join(dir, "worker.key")
	if err := os.WriteFile(keyPath, []byte(base64.StdEncoding.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	binPath := filepath.Join(dir, "gowa-voip-linux-amd64")
	payload := []byte("synthetic-worker-binary")
	if err := os.WriteFile(binPath, payload, 0o755); err != nil {
		t.Fatalf("write bin: %v", err)
	}

	var out bytes.Buffer
	if err := runSign([]string{"-key", keyPath, "-bin", binPath, "-version", "0.3.0", "-os", "linux", "-arch", "amd64"}, &out); err != nil {
		t.Fatalf("runSign: %v", err)
	}

	mBytes, err := os.ReadFile(binPath + ".json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	sig, err := os.ReadFile(binPath + ".sig")
	if err != nil {
		t.Fatalf("read sig: %v", err)
	}
	if !ed25519.Verify(pub, mBytes, sig) {
		t.Fatal("Ed25519 signature verification failed")
	}

	var m manifest
	if err := json.Unmarshal(mBytes, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	sum := sha256.Sum256(payload)
	if m.Version != "0.3.0" || m.Protocol != wire.Protocol || m.OS != "linux" || m.Arch != "amd64" || m.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected manifest: %+v", m)
	}
}
