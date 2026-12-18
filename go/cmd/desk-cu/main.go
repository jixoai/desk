// Command desk-cu hosts the Desk CU local API and its CLI surface.
//
// serve binds only to 127.0.0.1, writes <stateDir>/cu/endpoint.json and exits
// when its stdin pipe closes (the same parent-death watchdog as desk-rtc). It
// never installs a Windows service: session 0 cannot capture the desktop or
// inject input, so the user-session agent starts it instead.
package main

import (
	"os"

	"github.com/jixoai/desk/go/internal/cu/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
