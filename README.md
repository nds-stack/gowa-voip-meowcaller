# gowa-voip-meowcaller

Open-source `protocol: 1` 1:1 audio voice worker for GOWA (`go-whatsapp-web-multidevice`), backed by `github.com/nds-stack/meowcaller`.

- **Stdout discipline:** stdout carries only length-prefixed JSON `wire.Message` frames. Logging uses `zerolog.Nop()`; optional sanitized debug logs go to `/tmp/voip-debug.log` only when that file already exists.
- **Pinned dependency:** `go.mod` pins `github.com/purpshell/meowcaller` via `replace` to `github.com/nds-stack/meowcaller` at `dev/integration` (`625cbe5`, including PR #80 FFT cache, PR #81 CELP alloc fixes, `cdfWindow`, `SmplPitch`/`perc`/`lsf`/`celp` scratch buffers, and 8 CELP/pitch/FFT CPU optimizations). For local development against a checkout, use a gitignored `go.work`.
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

## Live VPS Benchmark

Measured on `linux/amd64` (`Intel Xeon Platinum 8160 @ 2.10 GHz`, `4 vCPU`, `7.8 GiB` RAM, kernel `7.0.0-48-generic`), `codec: mlow`, `relay_port: 3480` (except `v0.2.0`, which did not report `details.media`). All calls used real 1:1 WhatsApp incoming audio with active speech and silence segments.

| Metric | `gowa-voip v0.2.0` | `gowa-voip v0.2.1` | `gowa-voip-meowcaller v0.3.0` (`14fd156`) | **`gowa-voip-meowcaller v0.3.1` (`9477a11`)** |
| --- | ---: | ---: | ---: | ---: |
| Call duration / `pidstat` samples | active 15s (`15`) | 131s (`128`) | 161s (`152`) | **192s (`189`)** |
| CPU avg (`usr + sys`) | 54.50% (`47.5 + 7.0`) | 12.41% (`9.84 + 2.58`) | 7.74% (`5.32 + 2.42`) | **6.15%** (`3.90 + 2.24`) |
| CPU `min / p50 / p95 / max` | `51% / ~54% / ~57% / 57.4%` | `9% / 12% / 17% / 21%` | `2% / 6% / 15% / 40%` | **`2% / 5% / 13% / 17%`** *(no spikes)* |
| CPU active speech | 51–57% | 10–17% | 8–13% | **7–11%** *(start 12–17%)* |
| CPU idle (`DTX 0x10` on `v0.3.x`) | ~15–20% | ~9–11% | 2–5% | **2–5%** *(down to 2%)* |
| `perf` cycles/sec (`0` lost) | `1.25 B/s` (`822`/15s) | `0.27 B/s` (`380`/25s) | `0.17 B/s` (`276`/25s) | **`0.15 B/s`** (`274`/25s) |
| GC in Top-1% `perf` | — | `memclr 1.71%` | `scanobject 1.88%`, `spanSet.pop 1.60%` | **`0%` (none)** |
| Top hotspot (`.gopclntab`) | `mlow.fftRec` **38.04%** | `mlow.fftRec` **12.01%** | `celpFiltMa 1.34%`, `celpMultSymtoepl2 1.13%` (`fftRec` <1%) | `celpMultSymtoepl2 2.22%`, `celpGetMaxiK 1.42%`, `encodeSmplPulses 1.35%`, `SmplPitch 1.20%`, `notesleep 1.01%` |
| RAM RSS | 17.5 MB | 30.0–30.6 MB | 17.1–17.6 MB | **17.4–17.7 MB** |
| Packets / frames (`sent/recv/frames`) | — | `2155 / 1222 / 1221` | `2544 / 775 / 775` | **`3181 / 1184 / 1180`** |
| Errors (`auth/unknown/late/decode`) | — | `0 / 0 / 0 / 135` | `0 / 0 / 0 / 0` | **`0 / 0 / 4 / 0`** |
| Est. 8 concurrent calls (avg) | ~4.36 vCPU | ~0.99 vCPU | ~0.62 vCPU / ~140 MB | **~0.49 vCPU** / ~141 MB RAM |

> **Note:** `v0.3.1` (`9477a11` — adds `SmplPitch`, `perc`, `lsf`, and `celp` scratch buffers) cut loopback active MLow allocations by **−75.1% B/op** and **−65.7% allocs/op** vs `v0.3.0`, eliminating all GC overhead from Top-1% `perf` in production (**~8.9× lower CPU** than `v0.2.0` and **−50.4%** vs `v0.2.1`). All 4 `late_audio` packets match `1184 − 1180 = 4` with `decode_failures: 0`. `v0.3.2` (`625cbe5` — adds 8 CELP/pitch/FFT CPU optimizations; loopback active MLow median dropped **1.12 ms → 0.90 ms, −19.1%** vs `v0.3.1`) has been released; live VPS benchmark for `v0.3.2` is pending.

See [AGENTS.md](AGENTS.md) for the 3-repo workflow and [docs/vps-benchmark.md](docs/vps-benchmark.md) for staging/profiling commands.
