// Package blob implements a private, immutable HTTP object boundary. Clients
// receive no direct grants; the control service authorizes metadata before use.
package blob

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const MaxBytes int64 = 10 << 20

var ErrMissing = errors.New("object_missing")
var ErrStorage = errors.New("object_storage_failed")
var keyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}/[A-Za-z0-9_-]{1,80}/[A-Za-z0-9_-]{1,80}/[a-f0-9]{64}$`)

func filename(key string) (string, string, error) {
	if !keyPattern.MatchString(key) {
		return "", "", ErrStorage
	}
	digest := key[strings.LastIndexByte(key, '/')+1:]
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key))) + "." + digest, digest, nil
}

// Server owns a directory exclusively. Startup discards interrupted temporary
// writes. Atomic link + file/directory fsync makes visible objects immutable.
type Server struct {
	root  *os.Root
	dir   *os.File
	token string
	lock  *os.File
	gate  chan struct{}
	mu    sync.Mutex
}

func NewServer(path, token string) (*Server, error) {
	if len(token) < 32 || path == "" {
		return nil, ErrStorage
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	dir, err := os.Open(path)
	if err != nil {
		root.Close()
		return nil, err
	}
	lock, err := root.OpenFile(".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		root.Close()
		dir.Close()
		return nil, err
	}
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		root.Close()
		dir.Close()
		return nil, errors.New("object directory in use")
	}
	success := false
	defer func() {
		if !success {
			lock.Close()
		}
	}()
	entries, err := root.FS().Open(".")
	if err != nil {
		root.Close()
		dir.Close()
		return nil, err
	}
	entries.Close()
	files, err := os.ReadDir(path)
	if err != nil {
		root.Close()
		dir.Close()
		return nil, err
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".upload-") {
			if err = root.Remove(f.Name()); err != nil {
				root.Close()
				dir.Close()
				return nil, err
			}
		}
	}
	success = true
	return &Server{root: root, dir: dir, token: token, lock: lock, gate: make(chan struct{}, 8)}, nil
}
func (s *Server) Close() error { return errors.Join(s.root.Close(), s.dir.Close(), s.lock.Close()) }
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	default:
		http.Error(w, "capacity_unavailable", 503)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/objects/")
	name, digest, err := filename(key)
	if err != nil || !strings.HasPrefix(r.URL.Path, "/objects/") {
		http.Error(w, "invalid_object", 400)
		return
	}
	switch r.Method {
	case "PUT":
		if r.ContentLength < 1 || r.ContentLength > MaxBytes {
			http.Error(w, "invalid_size", 413)
			return
		}
		// A finite server read deadline also terminates clients that stop mid-upload.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
		temp, err := os.CreateTemp(s.root.Name(), ".upload-")
		if err != nil {
			http.Error(w, "storage_failed", 503)
			return
		}
		tempName := filepath.Base(temp.Name())
		defer s.root.Remove(tempName)
		defer temp.Close()
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(temp, h), io.LimitReader(r.Body, r.ContentLength+1))
		if err != nil || n != r.ContentLength || hex.EncodeToString(h.Sum(nil)) != digest {
			http.Error(w, "invalid_object", 422)
			return
		}
		if err = temp.Sync(); err == nil {
			err = temp.Close()
		}
		if err != nil {
			http.Error(w, "storage_failed", 503)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, e := s.root.Stat(name + ".dead"); e == nil {
			http.Error(w, "object_deleted", 410)
			return
		} else if !errors.Is(e, os.ErrNotExist) {
			http.Error(w, "storage_failed", 503)
			return
		}
		err = s.root.Link(tempName, name)
		if errors.Is(err, os.ErrExist) {
			// No write or response changes when an identical scoped object already exists.
			existing, e := s.root.Open(name)
			if e != nil {
				http.Error(w, "storage_failed", 503)
				return
			}
			info, e := existing.Stat()
			existing.Close()
			if e != nil || info.Size() != n {
				http.Error(w, "storage_failed", 503)
				return
			}
			err = nil
		}
		if err == nil {
			err = s.dir.Sync()
		}
		if err != nil {
			http.Error(w, "storage_failed", 503)
			return
		}
		w.WriteHeader(http.StatusCreated)
	case "GET":
		if _, e := s.root.Stat(name + ".dead"); e == nil {
			http.Error(w, "not_found", 404)
			return
		} else if !errors.Is(e, os.ErrNotExist) {
			http.Error(w, "storage_failed", 503)
			return
		}
		f, err := s.root.Open(name)
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "not_found", 404)
			return
		}
		if err != nil {
			http.Error(w, "storage_failed", 503)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			http.Error(w, "storage_failed", 503)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(st.Size()))
		_, _ = io.Copy(w, f)
	case "DELETE":
		s.mu.Lock()
		defer s.mu.Unlock()
		tombstone, e := s.root.OpenFile(name+".dead", os.O_CREATE|os.O_WRONLY, 0600)
		if e != nil {
			http.Error(w, "storage_failed", 503)
			return
		}
		e = tombstone.Sync()
		e = errors.Join(e, tombstone.Close())
		if e == nil {
			e = s.dir.Sync()
		}
		if e != nil {
			http.Error(w, "storage_failed", 503)
			return
		}
		err = s.root.Remove(name)
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		if err == nil {
			err = s.dir.Sync()
		}
		if err != nil {
			http.Error(w, "storage_failed", 503)
			return
		}
		w.WriteHeader(204)
	default:
		w.WriteHeader(405)
	}
}

type Client struct {
	base, token string
	http        *http.Client
}

func NewClient(base, token string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" || len(token) < 32 {
		return nil, ErrStorage
	}
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{Timeout: 35 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *Client) request(ctx context.Context, method, key string, body io.Reader, size int64) (*http.Response, error) {
	if _, _, err := filename(key); err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, method, c.base+"/objects/"+key, body)
	if err != nil {
		return nil, ErrStorage
	}
	r.ContentLength = size
	r.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(r)
	if err != nil {
		return nil, ErrStorage
	}
	return resp, nil
}
func (c *Client) Put(ctx context.Context, key string, body io.Reader, size int64) error {
	if size < 1 || size > MaxBytes {
		return ErrStorage
	}
	r, e := c.request(ctx, "PUT", key, body, size)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode != 201 {
		return ErrStorage
	}
	return nil
}
func (c *Client) Get(ctx context.Context, key string) ([]byte, error) {
	r, e := c.request(ctx, "GET", key, nil, 0)
	if e != nil {
		return nil, e
	}
	defer r.Body.Close()
	if r.StatusCode == 404 {
		return nil, ErrMissing
	}
	if r.StatusCode != 200 || r.ContentLength < 1 || r.ContentLength > MaxBytes {
		return nil, ErrStorage
	}
	b, e := io.ReadAll(io.LimitReader(r.Body, MaxBytes+1))
	if e != nil || len(b) != int(r.ContentLength) {
		return nil, ErrStorage
	}
	_, digest, _ := filename(key)
	if fmt.Sprintf("%x", sha256.Sum256(b)) != digest {
		return nil, ErrStorage
	}
	return b, nil
}
func (c *Client) Delete(ctx context.Context, key string) error {
	r, e := c.request(ctx, "DELETE", key, nil, 0)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode != 204 {
		return ErrStorage
	}
	return nil
}

// NewTLSClient keeps replica credentials on an authenticated HTTPS transport.
// Configuration is supplied only by trusted startup code; defaults are unchanged.
func NewTLSClient(base, token string, config *tls.Config) (*Client, error) {
	if !strings.HasPrefix(base, "https://") || config == nil || config.InsecureSkipVerify || config.RootCAs == nil || len(config.Certificates) == 0 {
		return nil, ErrStorage
	}
	c, err := NewClient(base, token)
	if err != nil {
		return nil, err
	}
	c.http.Transport = &http.Transport{TLSClientConfig: config.Clone(), MaxConnsPerHost: 4, MaxIdleConns: 4, IdleConnTimeout: time.Second}
	return c, nil
}
