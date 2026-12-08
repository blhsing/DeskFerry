package osuser

import "testing"

func TestAccountNameDropsTheDomain(t *testing.T) {
	for in, want := range map[string]string{`TMCNET\ben_hsing`: "ben_hsing", "blhsi": "blhsi", ` `: ""} {
		if got := accountName(in); got != want {
			t.Errorf("accountName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDisplayName(t *testing.T) {
	t.Logf("display name %q", DisplayName())
}
