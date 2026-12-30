# gowa-voip-meowcaller

Open-source `protocol: 1` 1:1 audio voice worker for GOWA (`go-whatsapp-web-multidevice`), backed by `github.com/nds-stack/meowcaller`.

- **Stdout discipline:** stdout carries only length-prefixed JSON `wire.Message` frames. Logging uses `zerolog.Nop()`; optional sanitized debug logs go to `/tmp/voip-debug.log` only when that file already exists.
- **Pinned dependency:** `go.mod` pins `github.com/purpshell/meowcaller` via `replace` to `github.com/nds-stack/meowcaller` at `dev/integration` (`fa95569`, including PR #80 FFT cache, PR #81 CELP alloc fixes, `cdfWindow`, `SmplPitch`/`perc`/`lsf`/`celp` scratch buffers, 8 CELP/pitch/FFT CPU optimizations, and 1-alloc encoder scratch reuse). For local development against a checkout, use a gitignored `go.work`.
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

## Live VPS Benchmark (`v0.2.0` → `v0.3.3`)

Measured on `linux/amd64` (`Intel Xeon Platinum 8160 @ 2.10 GHz`, `4 vCPU`, `7.8 GiB` RAM, kernel `7.0.0-48-generic`), `codec: mlow`, real 1:1 incoming WhatsApp audio calls with active speech and silence segments.

| Metric | `gowa-voip v0.2.0` | `gowa-voip v0.2.1` | `v0.3.0` (`14fd156`) | `v0.3.1` (`9477a11`) | `v0.3.2` (`625cbe5`) | **`v0.3.3` (`fa95569`, 1 alloc/op)** |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Call duration / `pidstat` samples | 15s (`15`) | 131s (`128`) | 161s (`152`) | 192s (`189`) | 171s (`169`) | **221s (`217`)** |
| Inbound audio density | — | 9.3 fr/s | 4.8 fr/s | 6.15 fr/s | 8.15 fr/s | **7.53 fr/s** |
| CPU avg (`usr + sys`, full call) | 54.50% (`47.5 + 7.0`) | 12.41% (`9.84 + 2.58`) | 7.74% (`5.32 + 2.42`) | 6.15% (`3.90 + 2.24`) | 6.62% (`4.24 + 2.38`) | **7.51%** (`4.92 + 2.58`)\* |
| CPU steady-state (`t=19..217s`, `n=199`) | — | — | — | — | — | **5.97%** |
| CPU `min / p50 / p95 / max` | `51 / ~54 / ~57 / 57.4%` | `9 / 12 / 17 / 21%` | `2 / 6 / 15 / 40%` | `2 / 5 / 13 / 17%` | `3 / 6 / 12 / 14%` | **`3 / 6 / 9 / 14%`** *(steady)* |
| CPU active speech | 51–57% | 10–17% | 8–13% | 7–11% | 7–11% | **6–8%** |
| CPU idle (`DTX 0x10` on `v0.3+`) | ~15–20% | ~9–11% | 2–5% | 2–5% | 3–5% | **3–5%** |
| `perf` cycles/s (`0` lost, 25s) | 1.25 B/s (`822`/15s) | 0.27 B/s (`380`) | 0.17 B/s (`276`) | 0.153 B/s (`274`) | 0.130 B/s (`250`) | **0.110 B/s** (`225`, **11.4×** < `v0.2.0`) |
| `mlow.*` hotspots (`>1%` `perf`) | `fftRec` 38.04% (+4 `celp*`) | `fftRec` 12.01% | `celpFiltMa` 1.34%, `celpMultSymtoepl2` 1.13% | `celpMultSymtoepl2` 2.22%, `celpGetMaxiK` 1.42%, `encodeSmplPulses` 1.35%, `SmplPitch` 1.20% | **0 functions >1%** | `SmplPitch` 2.51%, `fftExec` 1.25%, `smplPulseScratch.build` 1.10%, `peUpsampCCore` 1.00% |
| GC / `runtime.*` (`>1%` `perf`) | — | `memclr` 1.71% | `scanobject` 1.88%, `spanSet.pop` 1.60% | `notesleep` 1.01% | `newobject` 1.89% | **0 `runtime.*` symbols >1%** |
| RAM RSS | 17.5 MB | 30.0–30.6 MB | 17.1–17.6 MB | 17.4–17.7 MB | 17.3–17.8 MB | **17.0–17.6 MB** |
| Relay port | — | 3480 | 3480 | 3480 | 3480 | **3478** *(parallel 3478/3480 dial verified)* |
| Packets / frames (`sent/recv/frames`) | — | `2155 / 1222 / 1221` | `2544 / 775 / 775` | `3181 / 1184 / 1180` | `2848 / 1398 / 1393` | **`3604 / 1666 / 1664`** |
| Errors (`auth/unknown/late/decode`) | — | `0 / 0 / 0 / 135` | `0 / 0 / 0 / 0` | `0 / 0 / 4 / 0` | `0 / 0 / 5 / 0` | **`0 / 0 / 2 / 0`** |
| SHA-256 (`linux/amd64`) | `68afa823...aad1d7` | `25505ea0...a17b267` | `046e8ed6...da20609` | `bc10ea95...7e7e029` | `9026e6dd...96ae653` | `e5fab718...f5e844` |

\* `v0.3.3` had a brief startup burst (`21–55%`) during the first 18s (overall `min/p50/p95/max`: `3/6/14/55%`), then stayed flat at **5.97% avg / 9% p95 / 14% max** across the remaining 199s.

### `meowcaller` CI `benchstat` (`perf/mlow-scratch-reuse-cpu`, `p=0.000`, `n=10`)
- **`linux/amd64` (`AMD EPYC 7763`):** `945.9 µs → 896.2 µs` (`-5.25%`), `80,699 B → 225 B` (`-99.72%`), `132 → 1 alloc/op` (`-99.24%`)
- **`linux/arm64` (`ubuntu-24.04-arm`):** `688.9 µs → 654.5 µs` (`-5.00%`), `80,689 B → 210 B` (`-99.74%`), `132 → 1 alloc/op` (`-99.24%`)

### Capacity Estimate (`Xeon Platinum 8160`, `v0.3.3` steady-state)
- **8 concurrent calls:** `~0.48 vCPU` avg / `~0.72 vCPU` p95 / `~140 MB` RAM
- **30 concurrent calls:** `~1.79 vCPU` avg / `~2.70 vCPU` p95 / `~525 MB` RAM *(raise systemd `MemoryMax` above `384M` beyond ~18 concurrent calls)*

See [AGENTS.md](AGENTS.md) for the 3-repo workflow and [docs/vps-benchmark.md](docs/vps-benchmark.md) for staging/profiling commands.
