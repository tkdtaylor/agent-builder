package skill

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SelectForGoal selects a registered skill Manifest for goalText (ADR 066, ADR 067):
// pure, taking the registry as an explicit parameter (no hidden global), and
// deterministic. It evaluates specialized non-fallback skills in sorted key order
// ahead of fallback, matching goalText case-insensitively on word/phrase boundaries
// against each Manifest's Name, Keywords, and Description. On no match it returns
// registry[fallback]; if fallback itself is not registered, it returns a descriptive
// error.
func SelectForGoal(goalText string, registry map[string]Manifest, fallback string) (Manifest, error) {
	normalizedGoal := normalizeSpaces(strings.ToLower(goalText))

	names := make([]string, 0, len(registry))
	for name := range registry {
		if name == fallback {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if _, hasFallback := registry[fallback]; hasFallback {
		names = append(names, fallback)
	}

	for _, name := range names {
		m := registry[name]
		if matchesManifest(normalizedGoal, m) {
			return m, nil
		}
	}

	fb, ok := registry[fallback]
	if !ok {
		return Manifest{}, fmt.Errorf("skill.SelectForGoal: no skill matched %q and fallback %q is not registered", goalText, fallback)
	}
	return fb, nil
}

func matchesManifest(normalizedGoal string, m Manifest) bool {
	if containsPhraseOnBoundary(normalizedGoal, m.Name) {
		return true
	}
	for _, kw := range m.Keywords {
		if containsPhraseOnBoundary(normalizedGoal, kw) {
			return true
		}
	}
	return containsPhraseOnBoundary(normalizedGoal, m.Description)
}

func containsPhraseOnBoundary(normalizedGoal, rawPhrase string) bool {
	phrase := normalizeSpaces(strings.ToLower(rawPhrase))
	if phrase == "" || normalizedGoal == "" {
		return false
	}
	firstRune, _ := utf8.DecodeRuneInString(phrase)
	lastRune, _ := utf8.DecodeLastRuneInString(phrase)
	checkLead := isWordRune(firstRune)
	checkTrail := isWordRune(lastRune)

	offset := 0
	for offset <= len(normalizedGoal)-len(phrase) {
		idx := strings.Index(normalizedGoal[offset:], phrase)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(phrase)

		leadOK := true
		if checkLead && pos > 0 {
			prevRune, _ := utf8.DecodeLastRuneInString(normalizedGoal[:pos])
			leadOK = !isWordRune(prevRune)
		}
		trailOK := true
		if checkTrail && end < len(normalizedGoal) {
			nextRune, _ := utf8.DecodeRuneInString(normalizedGoal[end:])
			trailOK = !isWordRune(nextRune)
		}
		if leadOK && trailOK {
			return true
		}
		_, step := utf8.DecodeRuneInString(normalizedGoal[pos:])
		if step <= 0 {
			step = 1
		}
		offset = pos + step
	}
	return false
}

func normalizeSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return b.String()
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}
