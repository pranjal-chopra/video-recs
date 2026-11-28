package recommend

import (
	"regexp"
	"sort"
	"strings"
)

const MaxKeywords = 5

var keywordRe = regexp.MustCompile(`^[a-z0-9-]{2,30}$`)

// ValidationError is returned for bad keyword input and maps to HTTP 400.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// NormalizeKeywords parses "cooking, Sports,cooking" into ["cooking","sports"]:
// trimmed, lowercased, validated, deduplicated and sorted.
func NormalizeKeywords(raw string) ([]string, error) {
	if len(raw) > 300 {
		return nil, &ValidationError{"keywords parameter is too long"}
	}
	seen := make(map[string]struct{})
	var out []string
	for _, part := range strings.Split(raw, ",") {
		kw := strings.ToLower(strings.TrimSpace(part))
		if kw == "" {
			continue
		}
		if !keywordRe.MatchString(kw) {
			return nil, &ValidationError{"each keyword must be 2 to 30 characters: letters, digits or hyphen"}
		}
		if _, dup := seen[kw]; dup {
			continue
		}
		seen[kw] = struct{}{}
		out = append(out, kw)
	}
	if len(out) == 0 {
		return nil, &ValidationError{"provide 1 to 5 comma separated keywords, for example keywords=cooking,sports"}
	}
	if len(out) > MaxKeywords {
		return nil, &ValidationError{"at most 5 keywords are allowed"}
	}
	sort.Strings(out)
	return out, nil
}
