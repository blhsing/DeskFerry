// Package osuser reports the signed-in user's name as the operating system
// registers it, so a Work PC's sharing banner can say who is viewing it.
package osuser

import (
	"os/user"
	"strings"
)

// DisplayName returns the current user's full name, or the account name
// without its domain when no full name is registered, or "" when neither is
// known.
func DisplayName() string {
	if name := platformFullName(); name != "" {
		return name
	}
	current, err := user.Current()
	if err != nil {
		return ""
	}
	if name := strings.TrimSpace(current.Name); name != "" {
		return name
	}
	return accountName(current.Username)
}

// accountName strips a Windows domain or computer prefix ("TMCNET\ben").
func accountName(username string) string {
	if index := strings.LastIndexByte(username, '\\'); index >= 0 {
		username = username[index+1:]
	}
	return strings.TrimSpace(username)
}
