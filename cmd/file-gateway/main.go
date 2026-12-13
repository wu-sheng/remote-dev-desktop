// Command file-gateway serves file transfers for the Remote Development Desktop.
//
// It keeps transfers under --root (~/.local/share/remote-dev-desktop/transfers by default) and
// serves one private Unix socket (--socket, $XDG_RUNTIME_DIR/remote-dev-desktop/files.sock, or
// /run/user/<uid>/remote-dev-desktop/files.sock without XDG_RUNTIME_DIR), mode 0600 and open
// to this user's processes only. desktop-server proxies the browser's /desk-api/transfers to it,
// and the agents' MCP tools reach its private /control/ API on the same socket. It never
// listens on a network address.
//
//	file-gateway [--root DIR] [--socket PATH]            serve
//	file-gateway cleanup [--dry-run] [--socket PATH]     ask the running gateway to clean up,
//	                                                    and print only its aggregate counts
package main

import (
	"fmt"
	"os"

	"github.com/wu-sheng/remote-dev-desktop/internal/filegateway"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "cleanup" {
		os.Exit(runCleanup(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(os.Stdout, usageText)
		os.Exit(0)
	}
	os.Exit(runServe(args, os.Stderr, filegateway.New))
}
