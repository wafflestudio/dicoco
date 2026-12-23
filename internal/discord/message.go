package discord

import "unicode/utf16"

// SplitMessage cuts text into parts Discord accepts. The limit is counted in
// UTF-16 code units; leave room and preserve UTF-8.
func SplitMessage(text string) []string {
	var result []string
	start, units := 0, 0
	for index, r := range text {
		n := utf16.RuneLen(r)
		if units+n > 1900 {
			result = append(result, text[start:index])
			start = index
			units = 0
		}
		units += n
	}
	if start < len(text) {
		result = append(result, text[start:])
	}
	return result
}
