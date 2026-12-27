package outbound

import (
	"errors"
	"regexp"
)

const (
	// MaxTypes bounds how many message types one agent declares.
	MaxTypes          = 64
	maxTypeNameLength = 128
)

var typePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+/v[1-9][0-9]*$`)

// ValidateType accepts a dotted name with a version, such as service.observed/v1.
func ValidateType(name string) error {
	if len(name) > maxTypeNameLength || !typePattern.MatchString(name) {
		return errors.New("outbound message type must be a lowercase dotted name with a version, such as service.observed/v1")
	}
	return nil
}

// ValidateTypes checks the message types an agent declares.
func ValidateTypes(names []string) error {
	if len(names) > MaxTypes {
		return errors.New("agent message types must contain at most 64 entries")
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if err := ValidateType(name); err != nil {
			return err
		}
		if name == TaskFinishedType {
			return errors.New("agent message types must not include " + TaskFinishedType + ", which Commander sends itself")
		}
		if seen[name] {
			return errors.New("agent message types must be unique")
		}
		seen[name] = true
	}
	return nil
}
