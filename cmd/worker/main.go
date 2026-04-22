package main

import (
	"fmt"
	"os"
	"rooklet.local/rooklet/internal/clusterapp"
	"rooklet.local/rooklet/internal/command"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "-cluster-config" {
		if err := clusterapp.Run("worker", os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(command.Run("worker", os.Args[1:], os.Stdout, os.Stderr))
}
