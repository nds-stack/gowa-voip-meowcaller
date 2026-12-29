module github.com/nds-stack/gowa-voip-meowcaller

go 1.25.0

require (
	github.com/pion/datachannel v1.6.0
	github.com/pion/dtls/v3 v3.1.2
	github.com/pion/logging v0.2.4
	github.com/pion/sctp v1.9.4
	github.com/purpshell/meowcaller v0.0.0-20261229164253-14fd156a9f82
	github.com/rs/zerolog v1.35.1
)

require (
	filippo.io/edwards25519 v1.2.0 // indirect
	github.com/mattn/go-colorable v0.1.14 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/transport/v4 v4.0.1 // indirect
	github.com/polymorfa/hypermeow v0.0.0-20260906031440-90f9e4ec2c88 // indirect
	github.com/polymorfa/libsignal-protocol-go v0.2.3-0.20260806162910-a2adef2e8a11 // indirect
	go.mau.fi/util v0.9.12-0.20260717235539-f9ffa7eca58d // indirect
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
)

replace github.com/purpshell/meowcaller => github.com/nds-stack/meowcaller v0.0.0-20261229164253-14fd156a9f82
