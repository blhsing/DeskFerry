package winclip

import (
	"fmt"
	"strconv"
	"strings"
)

// HTMLFromCFHTML returns the HTML document inside Windows' "HTML Format"
// (a header of byte offsets followed by UTF-8 HTML).
func HTMLFromCFHTML(raw []byte) ([]byte, bool) {
	text := string(raw)
	offset := func(name string) int {
		index := strings.Index(text, name+":")
		if index < 0 {
			return -1
		}
		value := text[index+len(name)+1:]
		if end := strings.IndexAny(value, "\r\n"); end >= 0 {
			value = value[:end]
		}
		number, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return -1
		}
		return number
	}
	start, end := offset("StartHTML"), offset("EndHTML")
	if start < 0 || end < 0 {
		start, end = offset("StartFragment"), offset("EndFragment")
	}
	if start < 0 || end > len(raw) || start >= end {
		return nil, false
	}
	return []byte(strings.TrimRight(string(raw[start:end]), "\x00")), true
}

// CFHTMLFromHTML wraps an HTML document in Windows' "HTML Format" header,
// marking its body (or the whole document) as the fragment.
func CFHTMLFromHTML(document []byte) []byte {
	html := string(document)
	const startMark, endMark = "<!--StartFragment-->", "<!--EndFragment-->"
	if !strings.Contains(html, startMark) {
		lower := strings.ToLower(html)
		bodyStart, bodyEnd := strings.Index(lower, "<body"), strings.LastIndex(lower, "</body>")
		if bodyStart >= 0 && bodyEnd > bodyStart {
			open := strings.Index(html[bodyStart:], ">") + bodyStart + 1
			html = html[:open] + startMark + html[open:bodyEnd] + endMark + html[bodyEnd:]
		} else {
			html = "<html><body>" + startMark + html + endMark + "</body></html>"
		}
	}
	const format = "Version:0.9\r\nStartHTML:%010d\r\nEndHTML:%010d\r\nStartFragment:%010d\r\nEndFragment:%010d\r\n"
	headerLength := len(fmt.Sprintf(format, 0, 0, 0, 0))
	fragmentStart := headerLength + strings.Index(html, startMark) + len(startMark)
	fragmentEnd := headerLength + strings.Index(html, endMark)
	header := fmt.Sprintf(format, headerLength, headerLength+len(html), fragmentStart, fragmentEnd)
	return []byte(header + html)
}
