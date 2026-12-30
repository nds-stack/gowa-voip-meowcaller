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

## Live VPS Production Baseline (`v0.3.2`, 171s call, `8.15 fr/s`)
- CPU avg: **6.62%** (`4.24% usr + 2.38% sys`), Min/p50/p95/Max: **3% / 6% / 12% / 14%** (lowest peak, no spikes; +33% denser incoming voice than `v0.3.1` 6.15% at `6.15 fr/s`, vs `v0.3.0` 7.74% / max 40%, `v0.2.1` 12.41% / p95 17%, `v0.2.0` 54.50%).
- Active speech: **7–11%** CPU (mid-call 8–9%); silence DTX (`0x10`): **2–5%** CPU.
- RAM RSS: **17.3–17.8 MB** (vs `v0.2.1` 30.0–30.6 MB); est. 8 concurrent calls: **~0.53 vCPU / ~142 MB RAM** at `8.15 fr/s`.
- `relay_port: 3480`, `codec: mlow`, `2848 sent / 1398 recv / 1393 frames`, **0/0/5/0** (`auth/unknown/late/decode_failures`; 5 late matches `1398 - 1393`).
- `perf` (25s live capture): **`0.130 B/s`** (**−15%** vs `v0.3.1` `0.153 B/s`, **9.6×** < `v0.2.0`), **`0` `mlow.*` functions > 1%**. Remaining Top-1%: `runtime.newobject 1.89%` + Linux kernel (`sysret 2.48%`, `write_msr 1.61%`, `futex 1.00%`).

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
