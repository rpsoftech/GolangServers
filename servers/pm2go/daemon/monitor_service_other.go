//go:build !windows

package daemon

import "errors"

// Windows services exist only on Windows.
func queryService(name string) (serviceInfo, error) {
	return serviceInfo{}, errors.New("Windows services are only available on Windows")
}

// servicesSupported is false off Windows: monitor_service is refused at validation.
const servicesSupported = false
