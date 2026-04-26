// The standalone walkthrough serves immutable public assets only. Customer
// execution remains in the separately configured Linux controlplane/executor.
package main

import (
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"rooklet.local/rooklet/internal/control"
	"time"
)

func main() {
	address := flag.String("listen", "127.0.0.1:4173", "static UI listen address")
	health := flag.Bool("health", false, "probe static assets on local port 4173")
	flag.Parse()
	if *health {
		client := &http.Client{Timeout: 3 * time.Second}
		response, err := client.Get("http://127.0.0.1:4173/console/index.html")
		if err != nil {
			os.Exit(1)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, 4096))
		if err != nil || response.StatusCode != 200 || len(data) < 100 {
			os.Exit(1)
		}
		return
	}
	server := &http.Server{Addr: *address, Handler: control.ConsoleHandler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	log.Print("Rooklet static walkthrough; no backend or credentials configured")
	log.Fatal(server.ListenAndServe())
}
