package releaseworkflow

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
)

// Actions holds the release actions every generated agent carries under
// .github/actions. Commander's CI keeps them identical to its own copy.
//
//go:embed actions
var Actions embed.FS

// ActionFiles lists the generated repository paths of the release actions.
func ActionFiles() []string {
	var names []string
	_ = fs.WalkDir(Actions, "actions", func(name string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			names = append(names, ".github/"+name)
		}
		return err
	})
	return names
}

// ValidateAction requires a generated release action file to match the
// reviewed copy byte for byte, so a release check cannot be weakened.
func ValidateAction(name string, data []byte) error {
	expected, err := Actions.ReadFile(name[len(".github/"):])
	if err != nil || !bytes.Equal(expected, data) {
		return fmt.Errorf("%s must be the unmodified release action", name)
	}
	return nil
}
