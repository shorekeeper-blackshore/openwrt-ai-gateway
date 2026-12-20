package gateway

import (
	"regexp"
	"sort"
)

var (
	secretToken  = regexp.MustCompile(`\[\[AGW_SECRET:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\]\]`)
	markupSecret = regexp.MustCompile(`(?is)<secret>(.*?)</secret>`)
	pemSecret    = regexp.MustCompile(`(?s)-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----.*?-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----`)
	bearerSecret = regexp.MustCompile(`(?im)(?:^|[^A-Za-z0-9_-])authorization["']?[\t ]*[:=：][\t ]*["']?(?:bearer|basic)[\t ]+([A-Za-z0-9_+/=.~-]+)(?:$|[^A-Za-z0-9_+/=.~-])`)
	cookieSecret = regexp.MustCompile(`(?im)(?:^|[^A-Za-z0-9_-])(?:cookie|set-cookie)["']?[\t ]*[:=：][\t ]*["']?([^\r\n"']+)`)
	knownSecret  = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])((?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,}|sk-(?:proj-|ant-|svcacct-)?[A-Za-z0-9_-]{20,}|aigw_[A-Za-z0-9_-]{20,}|AIza[A-Za-z0-9_-]{35}|(?:AKIA|ASIA)[A-Z0-9]{16}|xox[baprs]-[A-Za-z0-9-]{10,}|eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}))(?:$|[^A-Za-z0-9_-])`)
)

type secretSpan struct {
	start, end, valueStart, valueEnd, priority int
	reference                                  bool
}

func findSecrets(s string) []secretSpan {
	var hits []secretSpan
	for priority, re := range []*regexp.Regexp{markupSecret, secretToken, pemSecret, bearerSecret, cookieSecret, knownSecret} {
		offset := 0
		for offset < len(s) {
			m := re.FindStringSubmatchIndex(s[offset:])
			if m == nil {
				break
			}
			for i := range m {
				if m[i] >= 0 {
					m[i] += offset
				}
			}
			if len(m) == 2 {
				m = append(m, m[0], m[1])
			}
			a, z := m[2], m[3]
			offset = max(z, m[0]+1)
			h := secretSpan{start: a, end: z, valueStart: a, valueEnd: z, priority: priority}
			if priority == 0 {
				h.start, h.end, h.valueStart, h.valueEnd = m[0], m[1], m[2], m[3]
			}
			if priority == 1 {
				h.start, h.end, h.valueStart, h.valueEnd, h.reference = m[0], m[1], m[0], m[1], true
			}
			hits = append(hits, h)
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].start != hits[j].start {
			return hits[i].start < hits[j].start
		}
		return hits[i].priority < hits[j].priority
	})
	out := hits[:0]
	for _, h := range hits {
		if len(out) > 0 && h.start < out[len(out)-1].end {
			if h.end > out[len(out)-1].end {
				out[len(out)-1].end, out[len(out)-1].valueEnd, out[len(out)-1].reference = h.end, h.valueEnd, false
			}
			continue
		}
		out = append(out, h)
	}
	return out
}

func suspiciousSecret(s string) bool { return len(findSecrets(s)) != 0 }
func secretField(string) bool        { return false }
