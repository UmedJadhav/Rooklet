package blob

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBlobProcess(t *testing.T) {
	dir := os.Getenv("ROOKLET_BLOB_CRASH_DIR")
	if dir == "" {
		return
	}
	s, e := NewServer(dir, strings.Repeat("x", 32))
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(s)
	fmt.Println("URL " + server.URL)
	select {}
}
func TestBlobProcessKillDurability(t *testing.T) {
	dir := t.TempDir()
	token := strings.Repeat("x", 32)
	start := func() (*exec.Cmd, *Client) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestBlobProcess$")
		cmd.Env = append(os.Environ(), "ROOKLET_BLOB_CRASH_DIR="+dir)
		stdout, e := cmd.StdoutPipe()
		if e != nil {
			t.Fatal(e)
		}
		cmd.Stderr = os.Stderr
		if e = cmd.Start(); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		line := make(chan string, 1)
		go func() {
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				if strings.HasPrefix(scanner.Text(), "URL ") {
					line <- strings.TrimPrefix(scanner.Text(), "URL ")
					return
				}
			}
			line <- ""
		}()
		select {
		case url := <-line:
			if url == "" {
				cmd.Process.Kill()
				cmd.Wait()
				t.Fatal("blob startup failed")
			}
			c, e := NewClient(url, token)
			if e != nil {
				t.Fatal(e)
			}
			return cmd, c
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			cmd.Wait()
			t.Fatal("blob startup timeout")
		}
		return nil, nil
	}
	kill := func(cmd *exec.Cmd) {
		t.Helper()
		if e := cmd.Process.Kill(); e != nil {
			t.Fatal(e)
		}
		_ = cmd.Wait()
	}
	ctx := context.Background()
	data := bytes.Repeat([]byte("x"), 1<<20)
	key := fmt.Sprintf("tenant/project/artifact/%x", sha256.Sum256(data))
	cmd, c := start()
	reader, writer := io.Pipe()
	t.Cleanup(func() { reader.Close(); writer.Close() })
	result := make(chan error, 1)
	go func() { result <- c.Put(ctx, key, reader, int64(len(data))) }()
	if _, e := writer.Write(data[:4096]); e != nil {
		t.Fatal(e)
	}
	for deadline := time.Now().Add(5 * time.Second); ; {
		files, _ := filepath.Glob(filepath.Join(dir, ".upload-*"))
		if len(files) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no active partial write")
		}
		time.Sleep(time.Millisecond)
	}
	kill(cmd)
	writer.Close()
	if e := <-result; e == nil {
		t.Fatal("partial PUT succeeded")
	}
	cmd, c = start()
	if _, e := c.Get(ctx, key); !errors.Is(e, ErrMissing) {
		t.Fatal(e)
	}
	if e := c.Put(ctx, key, bytes.NewReader(data), int64(len(data))); e != nil {
		t.Fatal(e)
	}
	kill(cmd)
	cmd, c = start()
	got, e := c.Get(ctx, key)
	if e != nil || !bytes.Equal(got, data) {
		t.Fatal("acknowledged object lost", e)
	}
	if e = c.Delete(ctx, key); e != nil {
		t.Fatal(e)
	}
	kill(cmd)
	cmd, c = start()
	defer kill(cmd)
	if e = c.Put(ctx, key, bytes.NewReader(data), int64(len(data))); e == nil {
		t.Fatal("durable tombstone lost")
	}
	files, _ := filepath.Glob(filepath.Join(dir, ".upload-*"))
	if len(files) != 0 {
		t.Fatal(files)
	}
}
