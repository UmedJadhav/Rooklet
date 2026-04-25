package control

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"rooklet.local/rooklet/internal/blob"
	"strings"
	"testing"
	"time"
)

// Each child runs real durable metadata and the real HTTP object client. The
// parent SIGKILLs it after an observed transition, then opens a fresh Store.
func TestCrashWriter(t *testing.T) {
	if os.Getenv("ROOKLET_CRASH_CHILD") != "1" {
		return
	}
	ctx := context.Background()
	s, e := Open(os.Getenv("ROOKLET_CRASH_DB"))
	if e != nil {
		t.Fatal(e)
	}
	client, e := blob.NewClient(os.Getenv("ROOKLET_CRASH_BLOB"), strings.Repeat("x", 32))
	if e != nil {
		t.Fatal(e)
	}
	service := NewService(s, client, checkValidator{})
	sc := Scope{"tenant", "project"}
	stop := func(state string) {
		if state == os.Getenv("ROOKLET_CRASH_AT") {
			fmt.Println("TRANSITION " + state)
			select {}
		}
	}
	service.afterTransition = stop
	data := []byte("crash-fixture")
	_, e = s.Allocate(ctx, sc, "artifact", fmt.Sprintf("%x", sha256.Sum256(data)), "code", int64(len(data)), "allocate")
	if e != nil {
		t.Fatal(e)
	}
	stop("allocated")
	if e = service.Upload(ctx, sc, "artifact", bytes.NewReader(data)); e != nil {
		t.Fatal(e)
	}
	if e = service.Finalize(ctx, sc, "artifact"); e != nil {
		t.Fatal(e)
	}
	_, e = s.CreateRelease(ctx, sc, Release{ID: "release", Endpoint: "endpoint", Artifact: "artifact", Config: "config", ABI: "function-abi-v1"}, "release")
	if e != nil {
		t.Fatal(e)
	}
	stop("release")
	_, e = s.Publish(ctx, sc, "endpoint", "release", 0, "publish")
	if e != nil {
		t.Fatal(e)
	}
	stop("publish")
}
func TestActualProcessCrashMatrix(t *testing.T) {
	for _, phase := range []string{"allocated", "object-committed", "uploaded", "validating", "ready", "release", "publish"} {
		t.Run(phase, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "meta.db")
			s, e := Open(path)
			if e != nil {
				t.Fatal(e)
			}
			sc := Scope{"tenant", "project"}
			for _, e := range []error{s.BootstrapTenant(ctx, sc.Tenant), s.CreateProject(ctx, sc, "project"), s.CreateEndpoint(ctx, sc, "endpoint", "ep"), s.CreateVersion(ctx, sc, "config", "config", "{}", "config")} {
				if e != nil {
					t.Fatal(e)
				}
			}
			s.Close()
			b, e := blob.NewServer(t.TempDir(), strings.Repeat("x", 32))
			if e != nil {
				t.Fatal(e)
			}
			server := httptest.NewServer(b)
			defer server.Close()
			defer b.Close()
			client, _ := blob.NewClient(server.URL, strings.Repeat("x", 32))
			cmd := exec.Command(os.Args[0], "-test.run=^TestCrashWriter$")
			cmd.Env = append(os.Environ(), "ROOKLET_CRASH_CHILD=1", "ROOKLET_CRASH_DB="+path, "ROOKLET_CRASH_BLOB="+server.URL, "ROOKLET_CRASH_AT="+phase)
			out, e := cmd.StdoutPipe()
			if e != nil {
				t.Fatal(e)
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if e = cmd.Start(); e != nil {
				t.Fatal(e)
			}
			done := make(chan string, 1)
			go func() {
				scanner := bufio.NewScanner(out)
				for scanner.Scan() {
					if strings.HasPrefix(scanner.Text(), "TRANSITION ") {
						done <- scanner.Text()
						return
					}
				}
				done <- ""
			}()
			select {
			case line := <-done:
				if line != "TRANSITION "+phase {
					cmd.Process.Kill()
					cmd.Wait()
					t.Fatal(line, stderr.String())
				}
			case <-time.After(15 * time.Second):
				cmd.Process.Kill()
				cmd.Wait()
				t.Fatal("transition timeout", stderr.String())
			}
			if e = cmd.Process.Kill(); e != nil {
				t.Fatal(e)
			}
			_ = cmd.Wait()
			s, e = Open(path)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			service := NewService(s, client, checkValidator{})
			before, e := s.Endpoint(ctx, sc, "endpoint")
			if e != nil {
				t.Fatal(e)
			}
			if phase != "publish" && before.Generation != 0 {
				t.Fatal("partial route", before)
			}
			// Advance only durable lease timestamps to model expiry without a 45s sleep.
			if _, e = s.db.Exec("UPDATE artifacts SET lease=0"); e != nil {
				t.Fatal(e)
			}
			if e = service.Reconcile(ctx, 100); e != nil {
				t.Fatal(e)
			}
			data := []byte("crash-fixture")
			if _, e = s.Allocate(ctx, sc, "artifact", fmt.Sprintf("%x", sha256.Sum256(data)), "code", int64(len(data)), "allocate"); e != nil {
				t.Fatal(e)
			}
			if e = service.Upload(ctx, sc, "artifact", bytes.NewReader(data)); e != nil {
				t.Fatal(e)
			}
			if e = service.Finalize(ctx, sc, "artifact"); e != nil {
				t.Fatal(e)
			}
			_, e = s.CreateRelease(ctx, sc, Release{ID: "release", Endpoint: "endpoint", Artifact: "artifact", Config: "config", ABI: "function-abi-v1"}, "release")
			if e != nil {
				t.Fatal(e)
			}
			event, e := s.Publish(ctx, sc, "endpoint", "release", 0, "publish")
			if e != nil || event.Generation != 1 {
				t.Fatal(event, e)
			}
			pending, e := s.Pending(ctx, 100)
			if e != nil || len(pending) != 1 {
				t.Fatal(pending, e)
			}
			got, e := service.ReadArtifact(ctx, sc, "artifact")
			if e != nil || !bytes.Equal(got, data) {
				t.Fatal(e)
			}
			t.Logf("killed_after=%s recovered_generation=%d outbox=%d bytes=%d", phase, event.Generation, len(pending), len(got))
		})
	}
}
