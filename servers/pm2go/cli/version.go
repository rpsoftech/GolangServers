package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/rpsoftech/golang-servers/utility/updater"
)

// versionInfo is what `pm2go version --json` prints. The install self-test
// of an update parses it, so keep the field names.
type versionInfo struct {
	Version   string `json:"version"`
	Channel   string `json:"channel"`
	Published bool   `json:"published"`
	Commit    string `json:"commit,omitempty"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
}

func currentVersionInfo() versionInfo {
	v := versionInfo{Version: Version, Channel: updater.BuildEnv, Published: updater.Published(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				v.Commit = s.Value[:7]
			}
		}
	}
	return v
}

func cmdVersion(args []string) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	if _, _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	v := currentVersionInfo()
	if *asJSON {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
		return nil
	}
	ch := v.Channel
	if ch == "" {
		ch = "none (development build: never updates itself)"
	}
	fmt.Printf("pm2go %s\nchannel: %s\n", v.Version, ch)
	if v.Commit != "" {
		fmt.Println("commit:", v.Commit)
	}
	fmt.Printf("os/arch: %s/%s\n", v.OS, v.Arch)
	return nil
}
