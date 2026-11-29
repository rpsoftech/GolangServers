// pm2go is an internal process manager modelled on PM2.
package main

import (
	"os"

	"github.com/rpsoftech/golang-servers/servers/pm2go/cli"
)

// version is the release number utility/deploy injects with
// -ldflags "-X main.version=<N>"; empty for local and tag builds.
var version string

func main() {
	if version != "" {
		cli.Version = version
	}
	os.Exit(cli.Main(os.Args[1:]))
}
