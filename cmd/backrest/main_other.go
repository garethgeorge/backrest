//go:build !windows && !linux && !darwin

package main

import (
	"context"
	"flag"
	"os"
)

func main() {
	flag.Parse()
	if err := runApp(context.Background()); err != nil {
		os.Exit(1)
	}
}
