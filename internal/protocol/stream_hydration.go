package protocol

import "strings"

const (
	streamPlaceholderPrefix = "[[AGW_SECRET:"
	streamPlaceholderSize   = len(streamPlaceholderPrefix) + 36 + 2
)

// hydrateStreamText returns the immediately safe text and a copy of the one
// possible incomplete marker suffix. Replacement output is never rescanned.
func hydrateStreamText(restore func(string) string, tail, fragment string, final bool) (string, string) {
	value := tail + fragment
	var out strings.Builder
	search, written := 0, 0
	for search < len(value) {
		i := strings.IndexByte(value[search:], '[')
		if i < 0 {
			break
		}
		i += search
		n := min(len(value)-i, streamPlaceholderSize)
		if !streamPlaceholderPrefixMatch(value[i : i+n]) {
			search = i + 1
			continue
		}
		if n < streamPlaceholderSize {
			if !final {
				out.WriteString(value[written:i])
				return out.String(), strings.Clone(value[i:])
			}
			break
		}
		out.WriteString(value[written:i])
		out.WriteString(restore(value[i : i+n]))
		search = i + n
		written = search
	}
	if written == 0 {
		return value, ""
	}
	out.WriteString(value[written:])
	return out.String(), ""
}

func streamPlaceholderPrefixMatch(value string) bool {
	for i := range len(value) {
		c := value[i]
		switch j := i - len(streamPlaceholderPrefix); {
		case j < 0:
			if c != streamPlaceholderPrefix[i] {
				return false
			}
		case j >= 36:
			if c != ']' {
				return false
			}
		case j == 8 || j == 13 || j == 18 || j == 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}
