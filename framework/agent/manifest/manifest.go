package manifest

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"unicode/utf8"

	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/id"
	"github.com/distribution/reference"
	"go.yaml.in/yaml/v3"
)

const MaxBytes = 64 << 10

//go:embed agent.yaml.tmpl
var templateSource string

var releaseTemplate = template.Must(template.New("agent.yaml").Parse(templateSource))

type Manifest struct {
	SchemaVersion    int                    `yaml:"schema_version"`
	Type             string                 `yaml:"type"`
	Version          string                 `yaml:"version"`
	Responsibilities []string               `yaml:"responsibilities,omitempty"`
	Tags             []string               `yaml:"tags,omitempty"`
	Dependencies     []agents.Dependency    `yaml:"dependencies,omitempty"`
	Actions          []Action               `yaml:"actions,omitempty"`
	Native           map[string]NativeAsset `yaml:"native"`
	Docker           *Docker                `yaml:"docker"`
}

// Action describes a published capability, independently of runtime readiness.
type Action struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

func (a Action) Validate() error {
	if len(a.Name) > maxActionNameBytes || !actionPattern.MatchString(a.Name) {
		return errors.New("manifest action names must be safe names of at most 128 bytes")
	}
	if !validDescription(a.Description) {
		return errors.New("manifest action descriptions must be trimmed, nonblank UTF-8 text of at most 8192 bytes")
	}
	return nil
}

type NativeAsset struct {
	Asset  string `yaml:"asset"`
	SHA256 string `yaml:"sha256"`
}

type Docker struct {
	Image string `yaml:"image"`
}

var (
	versionPattern  = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	platformPattern = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9]+$`)
	assetPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	actionPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

const (
	maxDescriptionItems = 100
	maxDescriptionBytes = 8 << 10
	maxActionNameBytes  = 128
)

func ValidVersion(value string) bool {
	return value != "v0.0.0" && versionPattern.MatchString(value)
}

// Render validates a manifest and returns deterministic YAML bytes. Callers
// supply actual asset checksums and image digests and own file publication.
func Render(value Manifest) ([]byte, error) {
	if err := value.Validate(); err != nil {
		return nil, err
	}
	value.Actions = slices.Clone(value.Actions)
	slices.SortFunc(value.Actions, func(a, b Action) int { return cmp.Compare(a.Name, b.Name) })
	var output bytes.Buffer
	if err := releaseTemplate.Execute(&output, value); err != nil {
		return nil, fmt.Errorf("render agent manifest: %w", err)
	}
	if output.Len() > MaxBytes {
		return nil, fmt.Errorf("agent manifest exceeds %d bytes", MaxBytes)
	}
	return output.Bytes(), nil
}

func Parse(data []byte, version string) (Manifest, error) {
	if len(data) > MaxBytes {
		return Manifest{}, fmt.Errorf("agent manifest exceeds %d bytes", MaxBytes)
	}
	if !ValidVersion(version) {
		return Manifest{}, errors.New("requested version must be a nonzero stable vMAJOR.MINOR.PATCH tag")
	}

	var document yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&document); err != nil {
		return Manifest{}, fmt.Errorf("decode agent manifest: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return Manifest{}, errors.New("agent manifest must be a mapping")
	}
	if err := validateYAML(document.Content[0], 0); err != nil {
		return Manifest{}, fmt.Errorf("invalid agent manifest: %w", err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return Manifest{}, errors.New("agent manifest must contain exactly one YAML document")
	}

	var manifest Manifest
	decoder = yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode agent manifest fields: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return Manifest{}, err
	}
	if manifest.Version != version {
		return Manifest{}, fmt.Errorf("agent manifest version %q does not match requested version %q", manifest.Version, version)
	}
	return manifest, nil
}

// YAML's normal typed decoding coerces some scalar values into strings. Reject
// those coercions, aliases and duplicate keys before decoding the known fields.
func validateYAML(node *yaml.Node, depth int) error {
	if depth > 16 {
		return errors.New("manifest nesting is too deep")
	}
	if node.Anchor != "" || node.Kind == yaml.AliasNode {
		return errors.New("YAML anchors and aliases are not supported")
	}
	switch node.Kind {
	case yaml.MappingNode:
		return validateYAMLMapping(node, depth)
	case yaml.ScalarNode:
		if node.Tag != "!!str" {
			return errors.New("expected a string or mapping")
		}
		return nil
	default:
		return errors.New("expected a string or mapping")
	}
}

func validateYAMLMapping(node *yaml.Node, depth int) error {
	if node.Tag != "!!map" {
		return errors.New("unsupported mapping tag")
	}
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" {
			return errors.New("mapping keys must be plain strings")
		}
		if seen[key.Value] {
			return fmt.Errorf("duplicate key %q", key.Value)
		}
		seen[key.Value] = true
		if err := validateYAMLEntry(key.Value, value, depth); err != nil {
			return err
		}
	}
	return nil
}

// validateYAMLEntry checks one mapping value; top-level metadata lists and the
// schema version have their own shapes, everything else nests strings and maps.
func validateYAMLEntry(key string, value *yaml.Node, depth int) error {
	if depth == 0 && (key == "responsibilities" || key == "tags" || key == "actions" || key == "dependencies") {
		if err := validateMetadataList(value, key); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		return nil
	}
	if depth == 0 && key == "schema_version" {
		if value.Kind != yaml.ScalarNode || value.Tag != "!!int" || value.Anchor != "" {
			return errors.New("schema_version must be an integer")
		}
		return nil
	}
	if err := validateYAML(value, depth+1); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

func validateMetadataList(node *yaml.Node, field string) error {
	if node.Kind != yaml.SequenceNode || node.Tag != "!!seq" || node.Anchor != "" || len(node.Content) > maxDescriptionItems {
		return errors.New("expected a sequence of at most 100 entries")
	}
	if len(node.Content) == 0 && field != "dependencies" && field != "tags" {
		return errors.New("expected a nonempty sequence of at most 100 entries")
	}
	want := yaml.ScalarNode
	if field == "actions" || field == "dependencies" {
		want = yaml.MappingNode
	}
	for _, item := range node.Content {
		if item.Kind != want {
			return errors.New("sequence entry has an invalid shape")
		}
		if err := validateYAML(item, 2); err != nil {
			return err
		}
	}
	return nil
}

func (m Manifest) Validate() error {
	if m.SchemaVersion != 1 {
		return fmt.Errorf("unsupported agent manifest schema_version %d; expected 1", m.SchemaVersion)
	}
	// Check the eventual runtime ID shape without allocating an agent identity.
	runtimeType := strings.TrimSuffix(m.Type, "-agent")
	if !id.ValidType(m.Type) || !id.ValidRuntime(runtimeType+"-agent-00000000", id.Agent) {
		return errors.New("agent manifest type cannot form a valid agent ID")
	}
	if !ValidVersion(m.Version) {
		return errors.New("agent manifest version must be a nonzero stable vMAJOR.MINOR.PATCH tag")
	}
	if err := m.validateDescription(); err != nil {
		return err
	}
	if err := agents.ValidateTags(m.Tags); err != nil {
		return err
	}
	if err := agents.ValidateDependencies(m.Dependencies); err != nil {
		return err
	}
	return m.validateDelivery()
}

func (m Manifest) validateDelivery() error {
	if m.Native == nil && m.Docker == nil {
		return errors.New("agent manifest needs a native or Docker delivery mode")
	}
	if m.Native != nil && len(m.Native) == 0 {
		return errors.New("agent manifest native mode must contain at least one platform")
	}
	for platform, asset := range m.Native {
		if err := validateNativeAsset(platform, asset); err != nil {
			return err
		}
	}
	if m.Docker != nil {
		if err := validateImage(m.Docker.Image); err != nil {
			return err
		}
	}
	return nil
}

func validateNativeAsset(platform string, asset NativeAsset) error {
	if !platformPattern.MatchString(platform) {
		return fmt.Errorf("invalid native platform %q; expected GOOS/GOARCH", platform)
	}
	// IsLocal also rejects Windows device names, which can match the regex.
	if !assetPattern.MatchString(asset.Asset) || !filepath.IsLocal(asset.Asset) || strings.HasSuffix(asset.Asset, ".") {
		return fmt.Errorf("native platform %q needs a safe asset basename", platform)
	}
	if !validSHA256(asset.SHA256) {
		return fmt.Errorf("native platform %q needs a 64-character lowercase SHA-256 checksum", platform)
	}
	return nil
}

func (m Manifest) validateDescription() error {
	if m.Responsibilities != nil && len(m.Responsibilities) == 0 || len(m.Responsibilities) > maxDescriptionItems {
		return errors.New("manifest responsibilities must contain 1 to 100 entries when supplied")
	}
	for _, text := range m.Responsibilities {
		if !validDescription(text) {
			return errors.New("manifest responsibilities must be trimmed, nonblank UTF-8 text of at most 8192 bytes")
		}
	}
	if m.Actions != nil && len(m.Actions) == 0 || len(m.Actions) > maxDescriptionItems {
		return errors.New("manifest actions must contain 1 to 100 entries when supplied")
	}
	seen := make(map[string]bool, len(m.Actions))
	for _, action := range m.Actions {
		if err := action.Validate(); err != nil {
			return err
		}
		if seen[action.Name] {
			return errors.New("manifest action names must be unique")
		}
		seen[action.Name] = true
	}
	return nil
}

func validDescription(value string) bool {
	return value != "" && len(value) <= maxDescriptionBytes && strings.TrimSpace(value) == value && utf8.ValidString(value)
}

func validSHA256(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validateImage(image string) error {
	name, digest, ok := strings.Cut(image, "@sha256:")
	if !ok || !validSHA256(digest) {
		return errors.New("Docker image must be pinned by a lowercase SHA-256 digest")
	}
	parsed, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return fmt.Errorf("invalid Docker image reference: %w", err)
	}
	if _, tagged := parsed.(reference.Tagged); tagged {
		return errors.New("Docker image must use a digest without a tag")
	}
	if !strings.HasPrefix(name, reference.Domain(parsed)+"/") {
		return errors.New("Docker image must include its registry")
	}
	return nil
}

func (m Manifest) NativeFor(goos, goarch string) (NativeAsset, error) {
	if err := m.Validate(); err != nil {
		return NativeAsset{}, err
	}
	platform := goos + "/" + goarch
	asset, ok := m.Native[platform]
	if !ok {
		return NativeAsset{}, fmt.Errorf("agent package has no native executable for %s", platform)
	}
	return asset, nil
}

func (m Manifest) DockerImage() (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	if m.Docker == nil {
		return "", errors.New("agent package has no Docker image")
	}
	return m.Docker.Image, nil
}
