package winclip

import (
	"strings"
	"testing"
)

func TestCFHTMLRoundTrip(t *testing.T) {
	doc := "<html><head><style>td{color:red}</style></head><body><table><tr><td>報價</td></tr></table></body></html>"
	wrapped := CFHTMLFromHTML([]byte(doc))
	if !strings.HasPrefix(string(wrapped), "Version:0.9\r\nStartHTML:") {
		t.Fatalf("header %q", wrapped[:40])
	}
	back, ok := HTMLFromCFHTML(wrapped)
	if !ok || !strings.Contains(string(back), "<td>報價</td>") || !strings.Contains(string(back), "<style>") {
		t.Fatalf("round trip = %q, %v", back, ok)
	}
	fragmentStart := strings.Index(string(wrapped), "<!--StartFragment-->") + len("<!--StartFragment-->")
	if !strings.Contains(string(wrapped), "StartFragment:"+pad(fragmentStart)) {
		t.Fatalf("fragment offset wrong in %q", wrapped[:120])
	}
}

func pad(n int) string {
	s := "0000000000" + itoa(n)
	return s[len(s)-10:]
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for ; n > 0; n /= 10 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
	}
	return string(digits)
}

func TestHTMLFromCFHTMLRejectsGarbage(t *testing.T) {
	if _, ok := HTMLFromCFHTML([]byte("not a header")); ok {
		t.Fatal("garbage accepted")
	}
}
