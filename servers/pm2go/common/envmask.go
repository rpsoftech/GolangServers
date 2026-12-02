package common

import "strings"

// MaskedValue replaces the value of a secret environment variable.
const MaskedValue = "********"

// secretWords mark an environment variable name as secret.
var secretWords = []string{"TOKEN", "SECRET", "PASSWORD", "KEY"}

// IsSecretKey reports whether an environment variable name looks like it
// holds a secret (it contains TOKEN, SECRET, PASSWORD or KEY, any case).
func IsSecretKey(name string) bool {
	up := strings.ToUpper(name)
	for _, w := range secretWords {
		if strings.Contains(up, w) {
			return true
		}
	}
	return false
}

// MaskEnvLine masks the value of a KEY=VALUE line when the key looks secret.
func MaskEnvLine(kv string) string {
	k, _, ok := strings.Cut(kv, "=")
	if ok && IsSecretKey(k) {
		return k + "=" + MaskedValue
	}
	return kv
}
