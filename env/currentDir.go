package env

import (
	"os"
	"path/filepath"

	"github.com/rpsoftech/golang-servers/utility/ops/levellog"
)

var currentDirectory string = ""

func FindAndReturnCurrentDir() string {
	if currentDirectory != "" {
		return currentDirectory
	}
	levellog.Debugf("%d arguments: %v", len(os.Args), os.Args)
	if IsDev {
		current, err := os.Getwd()
		Check(err)
		currentDirectory = current
	} else {
		exePath, err := os.Executable()
		currentDirectory = filepath.Dir(exePath)
		Check(err)
	}
	return currentDirectory
}
func Check(e error) {
	if e != nil {
		panic(e)
	}
}
