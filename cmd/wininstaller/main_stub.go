//go:build !windows

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "rClone Cloud Drive Setup is only supported on Windows.")
	os.Exit(1)
}
