// Command wastegate explores, manages and cleans up Azure Storage, and looks
// inside Microsoft Fabric OneLake: what takes up space and what it costs, and
// in a storage account uploads, edits, downloads, tier changes, deletes,
// lifecycle rules and undo.
//
// It runs as a local app: a server on 127.0.0.1 that opens its interface in a
// browser window. "wastegate report" writes a self-contained HTML report
// instead. Run "wastegate -h" for the options.
package main

import (
	_ "embed"
	"os"

	"github.com/DaanvS151/wastegate/internal/app"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.5.13"

var (
	//go:embed LICENSE
	license string
	//go:embed THIRD_PARTY_NOTICES.txt
	notices string
)

func main() {
	os.Exit(app.Main(app.Build{Version: version, License: license, Notices: notices}, os.Args[1:]))
}
