//go:build !windows && !darwin

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "WhiteDesk 当前支持 Windows 与 macOS。")
	os.Exit(1)
}
