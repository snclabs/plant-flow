// Command plantflow is the command line of PlantFlowDB: serve, demo, query, bench, version.
package main

import "os"

// version is the version of the program. A release build sets it with
// -ldflags "-X main.version=<version>" (see scripts/build.sh).
var version = "dev"

func main() {
	os.Exit(guarded(os.Stderr, func() int {
		return run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv)
	}))
}
