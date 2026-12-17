package app

import (
	"net/http"
	"runtime"
)

// Who made Wastegate, where its source lives, and the terms it and the
// software inside it come under. The About panel shows them.
const (
	appAuthor  = "Daan Van Schalkwyk"
	appSource  = "https://github.com/DaanvS151/wastegate"
	appLicense = "MIT"
)

// The build's version and licence texts, set by Main from what the wastegate
// command embeds: LICENSE, and THIRD_PARTY_NOTICES.txt with the licence of
// every module linked into Wastegate, and of Go itself. TestThirdPartyNotices
// keeps that file complete; to rewrite it:
//
//	WASTEGATE_UPDATE_NOTICES=1 go test -run TestThirdPartyNotices ./internal/app
var (
	version           = "dev"
	licenseText       string
	thirdPartyNotices string
)

// aboutBasics goes into every page and report, so About works offline too.
func aboutBasics() map[string]string {
	return map[string]string{"author": appAuthor, "source": appSource, "license": appLicense}
}

// apiAbout adds what only the running app knows: the build, where it keeps its
// files, and the licence texts.
func (a *app) apiAbout(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"version": version, "go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH,
		"settings": a.cfg.path, "scans": scansDir(),
		"licenseText": licenseText, "notices": thirdPartyNotices,
	}
	for k, v := range aboutBasics() {
		out[k] = v
	}
	writeJSONResp(w, out)
}
