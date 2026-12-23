package config

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// envName matches the names allowed inside ${...}.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ExpandEnv replaces each ${NAME} in s with lookup's value and each $$ with $.
// Any other $ is kept. Values are not expanded again. An unset variable or a
// malformed ${...} is an error; a variable set to "" is not.
func ExpandEnv(s string, lookup func(string) (string, bool)) (string, error) {
	var out strings.Builder
	for {
		before, after, found := strings.Cut(s, "$")
		out.WriteString(before)
		if !found {
			return out.String(), nil
		}
		switch {
		case strings.HasPrefix(after, "$"):
			out.WriteByte('$')
			s = after[1:]
		case strings.HasPrefix(after, "{"):
			name, rest, closed := strings.Cut(after[1:], "}")
			if !closed {
				return "", errors.New("unterminated ${")
			}
			if !envName.MatchString(name) {
				// The braces may hold part of a secret, so they are not quoted.
				return "", errors.New("invalid variable name in ${...}")
			}
			value, ok := lookup(name)
			if !ok {
				return "", fmt.Errorf("environment variable %s is not set", name)
			}
			out.WriteString(value)
			s = rest
		default:
			out.WriteByte('$')
			s = after
		}
	}
}
