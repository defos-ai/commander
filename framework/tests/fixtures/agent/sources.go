package fixtures

import "strings"

// TaggedSourcesYAML lists two validation sources, one private, and an untagged one.
const TaggedSourcesYAML = `schema_version: 1
agents:
  python-check:
    description: Runs Python checks.
    source: github.com/defos-ai/validation-agents/python-check-agent@stable
    visibility: private
    tags: [validation]
  check-discovery:
    description: Finds checks.
    source: github.com/defos-ai/validation-agents/check-discovery-agent@stable
    visibility: public
    tags:
      - validation
      - discovery
  browser:
    description: Browses.
    source: github.com/defos-ai/commander-browser-agent@stable
    visibility: public
`

// RejectedSourceTags returns source lists whose tags are malformed.
func RejectedSourceTags() []string {
	replace := func(tags string) string {
		return strings.Replace(TaggedSourcesYAML, "tags: [validation]", tags, 1)
	}
	return []string{
		replace("tags: validation"),
		replace("tags: [Validation]"),
		replace("tags: [validation, validation]"),
		replace("tags: [7]"),
		replace("tags: [[validation]]"),
		replace("tags: {name: validation}"),
	}
}
