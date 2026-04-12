package blob

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImmutableDurableHTTPObjects(t *testing.T) {
	dir := t.TempDir()
	if e := os.WriteFile(filepath.Join(dir, ".upload-crashed"), []byte("partial"), 0600); e != nil {
		t.Fatal(e)
	}
	s, e := NewServer(dir, strings.Repeat("x", 32))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if _, e = os.Stat(filepath.Join(dir, ".upload-crashed")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	server := httptest.NewServer(s)
	defer server.Close()
	c, e := NewClient(server.URL, strings.Repeat("x", 32))
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	b := []byte("hello")
	key := fmt.Sprintf("tenant/project/artifact/%x", sha256.Sum256(b))
	for range 2 {
		if e = c.Put(ctx, key, bytes.NewReader(b), int64(len(b))); e != nil {
			t.Fatal(e)
		}
	}
	if e = c.Put(ctx, key, strings.NewReader("wrong"), 5); e == nil {
		t.Fatal("overwrite allowed")
	}
	got, e := c.Get(ctx, key)
	if e != nil || !bytes.Equal(got, b) {
		t.Fatal(string(got), e)
	}
	if _, e = c.Get(ctx, strings.Replace(key, "tenant/", "other/", 1)); !errors.Is(e, ErrMissing) {
		t.Fatal(e)
	}
	if e = c.Put(ctx, key, bytes.NewReader(b[:2]), 5); e == nil {
		t.Fatal("partial accepted")
	}
	if e = c.Delete(ctx, key); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Get(ctx, key); !errors.Is(e, ErrMissing) {
		t.Fatal(e)
	}
}

func TestDirectoryOwnershipAndDurableDeleteFence(t *testing.T) {
	dir := t.TempDir()
	token := strings.Repeat("x", 32)
	s, e := NewServer(dir, token)
	if e != nil {
		t.Fatal(e)
	}
	if other, e := NewServer(dir, token); e == nil {
		other.Close()
		t.Fatal("second writer accepted")
	}
	server := httptest.NewServer(s)
	c, _ := NewClient(server.URL, token)
	ctx := context.Background()
	data := []byte("late upload")
	key := fmt.Sprintf("tenant/project/late/%x", sha256.Sum256(data))
	started := make(chan struct{})
	resume := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- c.Put(ctx, key, &blockedReader{r: bytes.NewReader(data), started: started, resume: resume}, int64(len(data)))
	}()
	<-started
	if e = c.Delete(ctx, key); e != nil {
		t.Fatal(e)
	}
	close(resume)
	if e = <-result; e == nil {
		t.Fatal("late PUT crossed deletion tombstone")
	}
	server.Close()
	s.Close()
	s, e = NewServer(dir, token)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	server = httptest.NewServer(s)
	defer server.Close()
	c, _ = NewClient(server.URL, token)
	if _, e = c.Get(ctx, key); !errors.Is(e, ErrMissing) {
		t.Fatal(e)
	}
	if e = c.Put(ctx, key, bytes.NewReader(data), int64(len(data))); e == nil {
		t.Fatal("restart lost tombstone")
	}
}

type blockedReader struct {
	r       *bytes.Reader
	started chan struct{}
	resume  chan struct{}
	once    bool
}

func (r *blockedReader) Read(b []byte) (int, error) {
	if !r.once {
		r.once = true
		close(r.started)
		<-r.resume
	}
	return r.r.Read(b)
}
