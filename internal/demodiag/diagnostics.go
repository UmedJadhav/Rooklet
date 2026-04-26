// Package demodiag emits bounded, allowlisted diagnostics for owned demo state.
// It never returns request bodies, URLs, credentials, process names or arguments.
package demodiag

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func RequestError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "context_deadline"
	}
	if errors.Is(err, context.Canceled) {
		return "context_cancelled"
	}
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return "transport_timeout"
	}
	return "transport_failure"
}

func ResponseCode(code string) string {
	switch code {
	case "artifact_invalid", "invalid_artifact", "invalid_request", "not_found", "conflict", "capacity_unavailable", "temporarily_unavailable", "worker_unavailable", "timeout", "cancelled", "quota_rejected", "invalid_abi", "guest_trap", "internal_error":
		return code
	default:
		return "unrecognized_code"
	}
}

type Task struct {
	PID, TID, Parent int
	State            string
}
type Group struct {
	Path      string
	Populated int
	PIDs      []int
}
type Snapshot struct {
	Groups                 []Group
	Tasks                  []Task
	Unavailable, Truncated bool
}

func Scoped(group string) Snapshot {
	clean := filepath.Clean(group)
	if filepath.Dir(clean) != "/sys/fs/cgroup" || !strings.HasPrefix(filepath.Base(clean), "rooklet-") {
		return Snapshot{Unavailable: true}
	}
	return scoped(clean, "/proc")
}

func bounded(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, 16384))
}

func scoped(root, proc string) Snapshot {
	var result Snapshot
	seen := map[int]bool{}
	visited := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		visited++
		if visited > 2048 || len(result.Groups) >= 64 {
			result.Truncated = true
			return fs.SkipAll
		}
		if walkErr != nil {
			result.Unavailable = true
			return nil
		}
		if !entry.IsDir() {
			return nil
		}
		relative, _ := filepath.Rel(root, path)
		// Generated cgroup names only. Do not emit unexpected names.
		for _, c := range relative {
			if !(c == '.' || c == '/' || c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
				relative = "[redacted]"
				break
			}
		}
		group := Group{Path: relative, Populated: -1}
		events, e := bounded(filepath.Join(path, "cgroup.events"))
		if e != nil {
			result.Unavailable = true
		} else {
			fields := strings.Fields(string(events))
			for i := 0; i+1 < len(fields); i += 2 {
				if fields[i] == "populated" {
					if fields[i+1] == "0" {
						group.Populated = 0
					} else if fields[i+1] == "1" {
						group.Populated = 1
					}
				}
			}
		}
		data, e := bounded(filepath.Join(path, "cgroup.procs"))
		if e != nil {
			result.Unavailable = true
		}
		for _, raw := range strings.Fields(string(data)) {
			pid, e := strconv.Atoi(raw)
			if e != nil || pid <= 0 {
				continue
			}
			if len(group.PIDs) >= 128 || len(seen) >= 128 {
				result.Truncated = true
				break
			}
			group.PIDs = append(group.PIDs, pid)
			if seen[pid] {
				continue
			}
			seen[pid] = true
			dir, e := os.Open(filepath.Join(proc, raw, "task"))
			if e != nil {
				result.Unavailable = true
				continue
			}
			threads, e := dir.ReadDir(257)
			dir.Close()
			if e != nil && e != io.EOF {
				result.Unavailable = true
			}
			for _, thread := range threads {
				if len(result.Tasks) >= 256 {
					result.Truncated = true
					break
				}
				tid, e := strconv.Atoi(thread.Name())
				if e != nil || tid <= 0 {
					continue
				}
				data, e := bounded(filepath.Join(proc, raw, "task", thread.Name(), "stat"))
				if e != nil {
					result.Unavailable = true
					continue
				}
				// comm can contain spaces and parentheses; it is never included in output.
				end := strings.LastIndexByte(string(data), ')')
				if end < 0 {
					result.Unavailable = true
					continue
				}
				fields := strings.Fields(string(data[end+1:]))
				if len(fields) < 2 || len(fields[0]) != 1 || !strings.Contains("RSDZTtXxKWPI", fields[0]) {
					result.Unavailable = true
					continue
				}
				parent, e := strconv.Atoi(fields[1])
				if e != nil {
					result.Unavailable = true
					continue
				}
				result.Tasks = append(result.Tasks, Task{pid, tid, parent, fields[0]})
			}
		}
		result.Groups = append(result.Groups, group)
		return nil
	})
	if err != nil {
		result.Unavailable = true
	}
	return result
}
