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

## Live VPS Benchmark (`gowa-v10.11.1-bg.2` + `v0.3.0`)

161s live call (`152` `pidstat` samples + `25s` `perf`), `relay_port: 3480`, `codec: mlow`:

| Metric | `gowa-voip v0.2.1` | `gowa-voip-meowcaller v0.3.0` |
| --- | ---: | ---: |
| CPU avg | 12.4% | **7.74%** (`5.32% usr + 2.42% sys`) |
| CPU p95 | 17% | **15%** (`2% / 6% / 15% / 40%` min/p50/p95/max) |
| CPU idle (`DTX 0x10`) | — | **2–5%** (returns to 9–11% on speech) |
| RAM RSS | 30.6 MB | **17.1–17.6 MB** |
| Packets / frames | — | `2544 sent / 775 recv / 775 frames` |
| Errors (`auth/unknown/late/decode`) | — | **`0 / 0 / 0 / 0`** |

See [AGENTS.md](AGENTS.md) for the 3-repo workflow and remaining `perf` hotspots (`scanobject 1.88%`, `spanSet.pop 1.60%`, `celpFiltMa 1.34%`, `celpMultSymtoepl2 1.13%`), and [docs/vps-benchmark.md](docs/vps-benchmark.md) for staging/profiling commands.
