# Working on `gowa-voip-meowcaller`

Standalone open-source GOWA `protocol: 1` 1:1 audio voice worker backed by `github.com/nds-stack/meowcaller`.

## 3-Repo Architecture
1. **`nds-stack/meowcaller`** (`D:\project\meowcaller`): core codec & protocol (`mlow`, `relay`, `srtp`, `rtp`, `stun`, `signaling`). Keep `main` mirroring upstream; pinned in this repo's `go.mod` via `replace` to commit `fa95569` (`dev/integration`, pseudo-version `v0.0.0-20261230100442-fa9556915ce4`, includes PR #80 FFT cache, PR #81 CELP alloc fixes, `cdfWindow`, `SmplPitch`/`perc`/`lsf`/`celp` scratch buffers, 8 CELP/pitch/FFT CPU optimizations, and 1-alloc encoder scratch reuse).
2. **`nds-stack/go-whatsapp-web-multidevice`** (`D:\project\go-whatsapp-web-multidevice`): branch `exp/meowcaller-voip`, release tag **`gowa-v10.11.1-bg.2`** (CGO builds for `linux/amd64`, `linux/arm64`, `windows/amd64`). Only adds `-ldflags` override for `publicKey`/`pinnedVersion` and `voip-sign`. Public key embedded via GitHub Variable `VOIP_PUBLIC_KEY`.
3. **`nds-stack/gowa-voip-meowcaller`** (this repo): release tag **`v0.3.3`**. GitHub Actions (`.github/workflows/release.yml`) runs `go vet` + `go test -race`, builds static `CGO_ENABLED=0` binaries (`<= 32 MiB`), signs with `cmd/sign` using Secret **`VOIP_SIGNING_KEY`**, and publishes binaries + `.json` + `.sig` + `checksums.txt` to Releases.

## Key Rules
- **Stdout discipline:** stdout carries strictly length-prefixed JSON `wire.Message` frames (`protocol: 1`). Keep `zerolog.Nop()`. Opt-in sanitized debug logs go to `/tmp/voip-debug.log` only when that file already exists.
- **No secrets or local overrides in git:** never commit `worker.key`, `go.work`, `go.work.sum`, `dist/`, or binaries. Use `go.work` only for temporary local dev against `D:\project\meowcaller`.
- **Signaling contract (live-verified on WhatsApp):**
  - `preaccept`: `audio(16000)` -> `encopt(keygen=2)` -> `capability(ver=1, CapabilityPreaccept)`.
  - `accept`: `audio(16000)` -> `net(medium=2)` -> `encopt(keygen=2)` -> `metadata(peer_abtest_bucket_id_list="125208,94276")`.
  - `transport`: `net(medium=2, protocol=0)`.
- **Media & IPC invariants:** max 1 `pull` in flight (`40ms` timeout < `60ms` frame period); 1-byte `0x10` MLow inactive/DTX frame on zero PCM (live-verified); non-voice/DTX/empty packets never increment `DecodeFailures` or stop media; serialize all stdout writes via `writeMu`; fast `< 1s` relay cleanup on stdin EOF.
- **Relay:** `meowcaller/relay` uses UDP -> DTLS (`pion/dtls/v3`) -> SCTP (`pion/sctp`, unordered, `maxRetransmits: 0`) -> pre-negotiated DataChannel (`id=0`). Ports `3478` and `3480` are dialed in parallel; winning port reported in `Stats.RelayPort`.

## Live VPS Production Baseline (`v0.3.3`, 221s call, `7.53 fr/s`)
- CPU steady-state (`t=19..217s`, `n=199`): **5.97%** avg, Min/p50/p95/Max: **3% / 6% / 9% / 14%** (full call avg `7.51%` = `4.92% usr + 2.58% sys` due to 18s startup burst `21–55%`; overall `3/6/14/55%`).
- Active speech: **6–8%** CPU; silence DTX (`0x10`): **3–5%** CPU.
- RAM RSS: **17.0–17.6 MB** (vs `v0.2.1` 30.0–30.6 MB); capacity est.: 8 calls **~0.48 vCPU avg / ~0.72 p95 / ~140 MB**, 30 calls **~1.79 vCPU avg / ~2.70 p95 / ~525 MB**.
- `relay_port: 3478` (parallel 3478/3480 dial verified), `codec: mlow`, `3604 sent / 1666 recv / 1664 frames`, **0/0/2/0** (`auth/unknown/late/decode_failures`; 2 late matches `1666 - 1664`).
- `perf` (25s live capture): **`0.110 B/s`** (**11.4×** < `v0.2.0` `1.25 B/s`), **`0` `runtime.*` symbols > 1%**. Remaining `mlow.*` > 1%: `SmplPitch 2.51%`, `fftExec 1.25%`, `smplPulseScratch.build 1.10%`, `peUpsampCCore 1.00%`.

## Where to Edit
- **Codec/CPU/protocol tweaks** (`mlow`, `relay`, `srtp`, `rtp`, `stun`): edit `D:\project\meowcaller`, push commit, bump `go.mod` in this repo, push a new `vX.Y.Z` tag.
- **Worker/adapter tweaks** (DTX, `pull` backpressure, `opus` support, port racing, signaling, `Stats`, CI): edit this repo directly and push a new `vX.Y.Z` tag.

## Verification
```powershell
$env:GOWORK = "off"
go vet ./...
go test -race -count=1 ./...
go test -run='^$' -bench='^BenchmarkMediaLoopbackMLow' -benchmem ./internal/worker
```
