package demodiag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type timeoutError struct{}

func (timeoutError) Error() string   { return "secret transport payload" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestRequestClassificationNeverIncludesErrorText(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{
		{&url.Error{URL: "https://secret-user:credential@example.test/private", Err: context.DeadlineExceeded}, "context_deadline"},
		{fmt.Errorf("secret: %w", context.Canceled), "context_cancelled"},
		{timeoutError{}, "transport_timeout"},
		{errors.New("Bearer secret guest payload"), "transport_failure"},
	} {
		if got := RequestError(test.err); got != test.want {
			t.Fatal(got, test.want)
		}
	}
	if ResponseCode("artifact_invalid") != "artifact_invalid" {
		t.Fatal("lost validation code")
	}
	for _, code := range []string{"Bearer secret", "guest_payload", strings.Repeat("x", 8192)} {
		if ResponseCode(code) != "unrecognized_code" {
			t.Fatal("untrusted code emitted")
		}
	}
}

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestScopedTasksExcludeProcessTextAndUnownedProcesses(t *testing.T) {
	base := t.TempDir()
	group := filepath.Join(base, "group")
	proc := filepath.Join(base, "proc")
	put(t, filepath.Join(group, "cgroup.events"), "populated 1\nfrozen 0")
	put(t, filepath.Join(group, "cgroup.procs"), "42\n")
	put(t, filepath.Join(proc, "42/task/43/stat"), "43 (secret name ) value) D 7 0 0")
	put(t, filepath.Join(proc, "99/task/99/stat"), "99 (unrelated secret) R 1 0 0")
	snapshot := scoped(group, proc)
	if snapshot.Unavailable || len(snapshot.Tasks) != 1 || snapshot.Tasks[0] != (Task{42, 43, 7, "D"}) || snapshot.Groups[0].Populated != 1 {
		t.Fatalf("%+v", snapshot)
	}
	encoded, _ := json.Marshal(snapshot)
	if strings.Contains(string(encoded), "secret") || strings.Contains(string(encoded), "99") {
		t.Fatal("unscoped data emitted")
	}
	if !Scoped("/sys/fs/cgroup").Unavailable || !Scoped("/tmp/other").Unavailable {
		t.Fatal("unscoped root allowed")
	}
}
func TestSnapshotBoundsAndVanishedTasks(t *testing.T) {
	base := t.TempDir()
	group := filepath.Join(base, "group")
	proc := filepath.Join(base, "proc")
	put(t, filepath.Join(group, "cgroup.events"), "populated 1")
	put(t, filepath.Join(group, "cgroup.procs"), "42 99")
	for i := 1; i <= 300; i++ {
		put(t, filepath.Join(proc, "42/task", fmt.Sprint(i), "stat"), fmt.Sprintf("%d (private) S 7", i))
	}
	snapshot := scoped(group, proc)
	if !snapshot.Truncated || len(snapshot.Tasks) != 256 || !snapshot.Unavailable {
		t.Fatalf("bounds or vanished task not reported: %+v", snapshot)
	}
}
