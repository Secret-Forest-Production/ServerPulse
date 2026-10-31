package main

import (
	"fmt"
	"os"

	"github.com/Secret-Forest-Production/serverpulse/internal/cli"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

func main() {
	if err := cli.NewRoot().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(exitcode.Of(err))
	}
}
