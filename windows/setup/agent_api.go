//go:build windows

package windowssetup

import (
	"bytes"
	"strings"
)

// StatusText returns the component manager's status line (whether DeskFerry
// and the optional virtual network adapter are installed and running), as
// -windows-setup -cli-action status prints it. It needs no administrator
// rights.
func StatusText() (string, error) {
	var output bytes.Buffer
	if err := runCLI([]string{"-cli-action", "status"}, strings.NewReader(""), &output); err != nil {
		return "", err
	}
	return strings.TrimSpace(output.String()), nil
}
