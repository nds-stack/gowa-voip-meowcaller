package worker

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
)

const debugLogPath = "/tmp/voip-debug.log"

// debugLogger writes sanitized signaling/state summaries to /tmp/voip-debug.log
// ONLY if that file already exists (operator runs `touch /tmp/voip-debug.log`).
// Never logs to stdout/stderr and never writes keys, tokens, PCM, or raw identities.
type debugLogger struct {
	mu sync.Mutex
	f  *os.File
}

func openDebugLogger() *debugLogger {
	st, err := os.Lstat(debugLogPath)
	if err != nil || !st.Mode().IsRegular() {
		return &debugLogger{}
	}
	f, err := os.OpenFile(debugLogPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return &debugLogger{}
	}
	return &debugLogger{f: f}
}

func (d *debugLogger) Logf(format string, args ...any) {
	if d == nil || d.f == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.f == nil {
		return
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = fmt.Fprintf(d.f, "%s %s\n", ts, fmt.Sprintf(format, args...))
}

func (d *debugLogger) Close() {
	if d == nil || d.f == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.f != nil {
		_ = d.f.Close()
		d.f = nil
	}
}

func partTag(p *wire.Part) string {
	if p == nil {
		return ""
	}
	return p.Tag
}

func partTags(p *wire.Part) []string {
	if p == nil || len(p.Children) == 0 {
		return nil
	}
	out := make([]string, len(p.Children))
	for i, c := range p.Children {
		out[i] = c.Tag
	}
	return out
}

func partAttrKeys(p *wire.Part) []string {
	if p == nil || len(p.Attrs) == 0 {
		return nil
	}
	out := make([]string, 0, len(p.Attrs))
	for k := range p.Attrs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
