// Command acme is the example plugin's executable. The gateway runs
// `acme conduit manifest|call <tool>|view <name>`; `--dir` before `conduit`
// names another data directory.
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/example/acme"
)

func main() {
	args := os.Args[1:]
	dir := ""
	if len(args) >= 2 && args[0] == "--dir" {
		dir, args = args[1], args[2:]
	}
	if len(args) == 0 || args[0] != "conduit" {
		fmt.Fprintln(os.Stderr, "usage: acme [--dir DIR] conduit manifest|call <tool>|view <name>")
		os.Exit(2)
	}
	if err := acme.New(dir, time.Now).Main(args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "acme:", err)
		os.Exit(1)
	}
}
