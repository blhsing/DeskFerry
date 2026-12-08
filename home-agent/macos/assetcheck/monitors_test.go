package assetcheck

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// TestMonitorHelpers runs monitors_check.js against the page's monitors.js
// (monitor rectangles, fitting, input mapping, screen assignments, the
// floating bar's start) when Node.js is installed.
func TestMonitorHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is not installed")
	}
	script, _ := filepath.Abs("monitors_check.js")
	module, _ := filepath.Abs(filepath.Join("..", "assets", "monitors.js"))
	out, err := exec.Command(node, script, module).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
}
