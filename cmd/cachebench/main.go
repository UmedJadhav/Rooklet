// cachebench measures trusted synthetic policy workloads, not multi-tenant isolation.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"rooklet.local/rooklet/internal/engine"
	"runtime"
	"runtime/pprof"
	"time"
)

type Row struct {
	Trial  int
	Policy string
	Budget int
	Tenant string
	Index  int
	Nanos  int64
	Hit    bool
	Error  string
	Stats  engine.Stats
}

func main() {
	out := flag.String("out", "cache.json", "raw output")
	profile := flag.String("profile", "", "profile prefix")
	flag.Parse()
	if *profile != "" {
		f, e := os.Create(*profile + ".cpu")
		must(e)
		must(pprof.StartCPUProfile(f))
		defer f.Close()
		defer pprof.StopCPUProfile()
	}
	var rows []Row
	// Minimal valid module with a large custom section: artifact bytes vary without
	// changing behavior. The byte budget is exact; native-code size is unknown.
	artifact := func(i, size int) engine.Artifact {
		payload := make([]byte, size)
		copy(payload[1:], fmt.Sprint(i))
		data := []byte{0, 97, 115, 109, 1, 0, 0, 0, 1, 7, 1, 96, 2, 127, 127, 1, 127, 3, 2, 1, 0, 7, 7, 1, 3, 97, 100, 100, 0, 0, 10, 9, 1, 7, 0, 32, 0, 32, 1, 106, 11, 0}
		n := size
		for {
			b := byte(n & 127)
			n >>= 7
			if n != 0 {
				b |= 128
			}
			data = append(data, b)
			if n == 0 {
				break
			}
		}
		data = append(data, payload...)
		a, e := engine.NewArtifact(data, 10<<20)
		must(e)
		return a
	}
	for _, size := range []int{4096, 65536} {
		hot := artifact(0, size)
		for trial := 0; trial < 5; trial++ {
			for _, policy := range []string{"global-lru", "tenant-budget"} {
				c := engine.DefaultConfig()
				c.CacheArtifactBytes = 2 * hot.Size()
				c.CacheEntries = 16
				if policy == "tenant-budget" {
					c.TenantCacheBytes = map[string]int{"hot": hot.Size(), "churn": hot.Size()}
				}
				machine, e := engine.New(c)
				must(e)
				for i := 0; i < 250; i++ {
					tenant := "churn"
					a := artifact(i+1, size)
					if i%5 == 0 {
						tenant = "hot"
						a = hot
					}
					start := time.Now()
					p, timing, e := machine.CompileTenant(context.Background(), tenant, a, engine.Pure)
					row := Row{Trial: trial, Policy: policy, Budget: c.CacheArtifactBytes, Tenant: tenant, Index: i, Nanos: time.Since(start).Nanoseconds(), Hit: timing.CacheHit}
					if e != nil {
						row.Error = e.Error()
					}
					if p != nil {
						result, callErr := p.Call(context.Background(), "add", 1, 2)
						if callErr != nil {
							row.Error = callErr.Error()
						} else if len(result.Values) != 1 || result.Values[0] != 3 {
							row.Error = "incorrect guest result"
						}
						row.Nanos = time.Since(start).Nanoseconds()
						p.Close()
					}
					row.Stats = machine.Stats()
					rows = append(rows, row)
				}
				must(machine.Close(context.Background()))
				runtime.GC()
			}
		}
	}
	data, e := json.Marshal(rows)
	must(e)
	must(os.WriteFile(*out, data, 0644))
	if *profile != "" {
		f, e := os.Create(*profile + ".heap")
		must(e)
		must(pprof.WriteHeapProfile(f))
		must(f.Close())
	}
}
func must(e error) {
	if e != nil {
		panic(e)
	}
}
