# gowa-voip-meowcaller

Open-source `protocol: 1` 1:1 audio voice worker for GOWA (`go-whatsapp-web-multidevice`), backed by `github.com/nds-stack/meowcaller`.

- **Stdout discipline:** stdout carries only length-prefixed JSON `wire.Message` frames. Logging uses `zerolog.Nop()`; optional sanitized debug logs go to `/tmp/voip-debug.log` only when that file already exists.
- **Pinned dependency:** `go.mod` pins `github.com/purpshell/meowcaller` via `replace` to `github.com/nds-stack/meowcaller` at `perf/mlow-integrated` (`14fd156`, including PR #80 FFT cache & PR #81 CELP alloc fixes). For local development against a checkout, use a gitignored `go.work`.
- **Relay transport:** WhatsApp relay media runs **UDP → DTLS (`pion/dtls/v3`) → SCTP (`pion/sctp`, unordered, `maxRetransmits: 0`) → pre-negotiated DataChannel (`id=0`)**, dialing ports `3478` and `3480` in parallel and reporting the winning port in `wire.Stats.RelayPort`.
- **Media path:** 1:1 E2E-SRTP/RTP + MLow (16 kHz / 60 ms), max 1 `pull` in flight, `0x10` 1-byte inactive/DTX frame on silence, and safe handling of non-voice/DTX/empty packets.

## Automated GitHub Releases

Push a `vX.Y.Z` tag (e.g. `v0.3.0`) to build, test (`-race`), sign, and publish:
- `gowa-voip-linux-amd64` (+ `.json`, `.sig`)
- `gowa-voip-linux-arm64` (+ `.json`, `.sig`)
- `gowa-voip-windows-amd64.exe` (+ `.json`, `.sig`)
- `checksums.txt`

Required GitHub Secret:
- **`VOIP_SIGNING_KEY`** — base64 Ed25519 32-byte seed matching the `VOIP_PUBLIC_KEY` embedded in your custom GOWA build (never commit `worker.key`).

## Local Development

```powershell
# Tests (standalone, matches CI)
$env:GOWORK = "off"; go test -race -count=1 ./...

# Sign a binary locally
go run ./cmd/sign -key dist\vps-staging\worker.key -bin dist\gowa-voip-linux-amd64 -version 0.3.0 -os linux -arch amd64
```

See [docs/vps-benchmark.md](docs/vps-benchmark.md) for safe staging and VPS benchmark commands against `gowa-voip v0.2.1` (12.4% avg CPU, p95 17%, RSS 30 MB).
