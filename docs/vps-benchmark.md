# VPS Benchmark Guide (`gowa-voip-meowcaller` v0.3.0 vs `gowa-voip` v0.2.1)

## Baseline (`gowa-voip v0.2.1`)
- Active `mlow` call (`relay_port: 3480`): **12.4% avg CPU**, **p95 17%**, **RSS 30 MB**.

## Important note on `meowcaller` perf branches
The Step 3 local loopback benchmark (`3.90 ms/frame`, `1.67 MB / 3,786 allocs/op`, `fftRec` 19.43% cum) ran against `D:\project\meowcaller` on branch `perf/mlow-cdf-window` (`b7ac741`), which does **not** yet include:
- `perf/mlow-fft` (`a74e639`, PR #80 — cache FFT plans and eliminate per-node allocations)
- `perf/mlow-celp-alloc` (`339d318`, PR #81 — remove per-subframe FCB search allocations)

Both are already combined in branch **`perf/mlow-integrated`** (`14fd156`, which also includes `cdfWindow` stack scratch) in `nds-stack/meowcaller`. For the fairest CPU/alloc comparison against `gowa-voip v0.2.1`, rebuild the worker against `perf/mlow-integrated` (`14fd156`) — e.g. via a separate `git worktree` or pinning `14fd156` in `go.mod` on Linux/CI, without mutating `D:\project\meowcaller`.

## Safe separate staging on VPS (never overwrite `/opt/gowa/`)

Upload `dist/vps-staging/` to `/opt/gowa-exp/`:

```sh
sudo mkdir -p /opt/gowa-exp/voip-0.3.0
# copy gowa-meowcaller-linux-amd64 -> /opt/gowa-exp/
# copy gowa-voip-linux-amd64{,.json,.sig} -> /opt/gowa-exp/voip-0.3.0/
sudo chmod +x /opt/gowa-exp/gowa-meowcaller-linux-amd64 /opt/gowa-exp/voip-0.3.0/gowa-voip-linux-amd64
# DO NOT upload worker.key to the VPS.
```

Run against an isolated port/env pointing at the signed worker:

```sh
WHATSAPP_VOIP_PLUGIN_PATH=/opt/gowa-exp/voip-0.3.0/gowa-voip-linux-amd64 \
  /opt/gowa-exp/gowa-meowcaller-linux-amd64 rest --port 3001
```

## Live test checklist (1 inbound call)
1. **Active speech (~30s)** + **silence (>30s)**:
   - Confirm whether the official WhatsApp peer cleanly accepts the 1-byte `0x10` MLow inactive/DTX frame (no disconnect, no noise burst, audio resumes cleanly when speaking again).
   - If the peer rejects or glitches on `0x10`, fall back to caching one full `MlowEncoder.Encode(zeros)` payload.
2. **Collect CPU / RSS (`pidstat`) & hotspots (`perf`):**
   ```sh
   pidstat -u -r -p $(pgrep -f gowa-voip-linux-amd64) 1 60
   sudo perf record -F 99 -g -p $(pgrep -f gowa-voip-linux-amd64) -- sleep 20
   sudo perf report --stdio | head -n 40
   ```
3. **Collect GOWA call stats:**
   ```sh
   curl -s "http://127.0.0.1:3001/call/status?details=true" -H "X-Device-Id: <DEVICE>" | jq '.results.details.media'
   ```
   Check `relay_port` (`3480` or `3478`), `codec` (`mlow`), `packets_sent`, `packets_received`, `auth_failures`, `unknown_payloads`, `late_audio`, and `decode_failures`.
