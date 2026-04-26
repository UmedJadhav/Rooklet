// Trusted representative synthetic workloads, not a trained inference model.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	sdk "rooklet.local/rooklet/sdk/go"
	"runtime"
	"strings"
)

func main() {
	if err := sdk.Handle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/noop", "/cold":
			w.Write([]byte("ok"))
		case "/json":
			var v struct {
				Name   string
				Values []float64
			}
			if json.NewDecoder(r.Body).Decode(&v) != nil || len(v.Values) > 1024 {
				http.Error(w, "invalid", 400)
				return
			}
			sum := 0.0
			for _, x := range v.Values {
				sum += x
			}
			json.NewEncoder(w).Encode(map[string]any{"name": strings.ToUpper(v.Name), "sum": sum})
		case "/cpu":
			var sum uint64 = 1
			for i := uint64(0); i < 2000000; i++ {
				sum = (sum*1664525 + i) ^ 1013904223
			}
			fmt.Fprint(w, sum)
		case "/allocation":
			blocks := make([][]byte, 128)
			for i := range blocks {
				blocks[i] = make([]byte, 32<<10)
				for j := range blocks[i] {
					blocks[i][j] = byte(i + j)
				}
			}
			fmt.Fprint(w, blocks[127][100])
			runtime.KeepAlive(blocks)
		case "/output":
			w.Write([]byte(strings.Repeat("x", 256<<10)))
		case "/inference": // Synthetic dot product only; Phase 9 supplies trained model/golden vectors.
			weights := [8]float64{.1, -.2, .3, -.4, .5, -.6, .7, -.8}
			var features [8]float64
			if json.NewDecoder(r.Body).Decode(&features) != nil {
				http.Error(w, "invalid", 400)
				return
			}
			score := 0.0
			for i, x := range features {
				score += x * weights[i]
			}
			fmt.Fprint(w, score)
		default:
			http.Error(w, "unknown", 404)
		}
	})); err != nil {
		log.Fatal(err)
	}
}
