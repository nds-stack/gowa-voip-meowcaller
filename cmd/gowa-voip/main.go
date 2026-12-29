package main

import (
	"os"

	"github.com/nds-stack/gowa-voip-meowcaller/internal/worker"
)

// Overridable via -ldflags "-X main.version=0.3.0".
var version = "0.3.0"

func main() {
	w := worker.New(version, os.Stdin, os.Stdout)
	if err := w.Run(); err != nil {
		os.Exit(1)
	}
}
