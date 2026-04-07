package engine

import (
	"context"
	"github.com/tetratelabs/wazero/experimental"
	"sync/atomic"
	"testing"
	"time"
)

// The pinned engine's experimental notifier is used only as test observation,
// never a production interface or a substitute for adapter counters.
func TestModuleCloseNotifications(t *testing.T) {
	e := newEngine(t, Interpreter)
	p, _, err := e.Compile(context.Background(), artifact(t, "testdata/behavior.wasm"), Pure)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var closed atomic.Int32
	ctx := experimental.WithCloseNotifier(context.Background(), experimental.CloseNotifyFunc(func(context.Context, uint32) { closed.Add(1) }))
	for _, fn := range []string{"state", "trap", "loop"} {
		request, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
		_, _ = p.Call(request, fn)
		cancel()
	}
	if closed.Load() != 3 {
		t.Fatalf("closed %d modules, want 3", closed.Load())
	}
	if s := e.Stats(); s.ActiveInstances != 0 {
		t.Fatal(s)
	}
}
