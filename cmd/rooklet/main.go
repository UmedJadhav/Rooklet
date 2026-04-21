package main

import (
	"os"
	"rooklet.local/rooklet/internal/command"
)

func main() { os.Exit(command.Run("rooklet", os.Args[1:], os.Stdout, os.Stderr)) }
