package weave

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Fact-name kinds (docs/WEAVE.md D5, D8).
const (
	KindPlain = "plain"
	KindUser  = "user"
	KindTime  = "time"
	KindWorld = "world"
)

// FactName is a fact name taken apart. The name stays a plain string
// everywhere else; this exists so the rules that depend on its shape — who may
// assert it, whether the clock decides it — read one parse.
type FactName struct {
	Kind string
	// user:<handle>:<predicate>
	Handle string
	// time:<date>, zero when the date does not parse
	When time.Time
	// <ref>[@version]:<predicate>
	Ref       string
	Version   string
	Predicate string
}

// ParseFact classifies a name. It never fails: a name it cannot take apart is
// a plain fact, and ValidateFact is what refuses a malformed one at write time.
func ParseFact(name string) FactName {
	if rest, ok := strings.CutPrefix(name, "user:"); ok {
		handle, pred, _ := strings.Cut(rest, ":")
		return FactName{Kind: KindUser, Handle: handle, Predicate: pred}
	}
	if rest, ok := strings.CutPrefix(name, "time:"); ok {
		when, _ := parseWhen(rest)
		return FactName{Kind: KindTime, When: when}
	}
	// The predicate is what follows the last colon, because refs carry colons
	// of their own (gh:o/r#212). A version pin is what follows the last @ of
	// the rest.
	i := strings.LastIndexByte(name, ':')
	if i <= 0 || i == len(name)-1 || !strings.Contains(name[:i], ":") {
		return FactName{Kind: KindPlain, Predicate: name}
	}
	ref, pred := name[:i], name[i+1:]
	n := FactName{Kind: KindWorld, Ref: ref, Predicate: pred}
	if j := strings.LastIndexByte(ref, '@'); j > 0 && j < len(ref)-1 {
		n.Ref, n.Version = ref[:j], ref[j+1:]
	}
	return n
}

// parseWhen reads a `time:` date: a calendar day, which starts at local
// midnight, or a full RFC 3339 instant.
func parseWhen(s string) (time.Time, error) {
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

// ValidateFact refuses names that could never be matched or met. Whitespace is
// refused because a name is typed again by whoever asserts it, and a trailing
// space makes two names that print identically.
func ValidateFact(name string) error {
	if name == "" {
		return fmt.Errorf("a fact name cannot be empty")
	}
	if len(name) > 256 {
		return fmt.Errorf("fact name is longer than 256 bytes")
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("fact name %q contains whitespace or a control character", name)
		}
	}
	switch n := ParseFact(name); n.Kind {
	case KindUser:
		if n.Handle == "" || n.Predicate == "" {
			return fmt.Errorf("%q: want user:<handle>:<predicate>", name)
		}
	case KindTime:
		if n.When.IsZero() {
			return fmt.Errorf("%q: want time:YYYY-MM-DD or time:<RFC 3339 instant>", name)
		}
	}
	return nil
}
