//go:build !darwin

package osuser

// platformFullName is empty here: os/user already reports the full name
// (on Windows from the account's registered full name).
func platformFullName() string { return "" }
