# gowa-voip-meowcaller

Open-source `protocol: 1` voice worker for GOWA (`go-whatsapp-web-multidevice`), backed by `github.com/purpshell/meowcaller`.

- **Stdout discipline:** stdout carries only length-prefixed JSON `wire.Message` frames. Logging uses `zerolog.Nop()`.
- **Local development:** uses a gitignored `go.work` pointing to `D:\project\meowcaller`. Do **not** hardcode local `replace` paths in `go.mod`. For Linux/CI/VPS builds, point `go.mod` to the target commit of `github.com/nds-stack/meowcaller`.
- **Relay transport note:** verified in `meowcaller/relay/relay.go` (`ConnectRelayMedia`) that WhatsApp relay media runs **UDP → DTLS (`pion/dtls/v3`, self-signed, `InsecureSkipVerify`) → SCTP (`pion/sctp`, unordered, `maxRetransmits: 0`) → pre-negotiated DataChannel (`id=0`)**, carrying STUN/SRTP/RTCP binary packets inside the DataChannel.
- **VPS baseline to beat (`gowa-voip v0.2.1`):** 12.4% avg CPU (p95 17%), 30 MB RSS per active `mlow` call (`relay_port: 3480`).

## Step 1 Status

Implemented:
- Standalone module + local `go.work`
- `wire/` mirroring GOWA `protocol: 1`
- `internal/worker/` IPC loop (`hello`, `ping`/`pong` + `Stats`, `incoming`/`outgoing`, `event`, `answer`/`reject`/`hangup`, `signal`, `ok`, `accepted`, `ended`, EOF cleanup, strict call ID validation)
- `cmd/gowa-voip/` entrypoint (`-ldflags "-X main.version=0.3.0"`)
- Pipe unit tests

Not yet wired: live relay connection, STUN allocate, SRTP/RTP, and MLow/Opus media loop.

## Local Build, Sign, and Test

```powershell
# Run pipe unit tests
go test -race -count=1 ./...

# Build worker binary
go build -o dist/gowa-voip-windows-amd64.exe ./cmd/gowa-voip
```
