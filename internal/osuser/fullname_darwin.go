//go:build darwin

package osuser

import (
	"os/exec"
	"strings"
)

// platformFullName asks macOS for the account's full name; os/user leaves
// it empty in builds without cgo.
func platformFullName() string {
	out, err := exec.Command("/usr/bin/id", "-F").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
