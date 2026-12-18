// Package missiontest drives missions through an existing Commander test API
// using explicit decisions instead of a model.
package missiontest

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/host"
)

type Config struct {
	URL              string
	Credentials      host.BasicCredentials
	Timeout          time.Duration
	PollInterval     time.Duration
	HTTPClient       *http.Client
	MaxArtifactBytes int64
}

func (Config) String() string   { return "Commander mission test configuration" }
func (Config) GoString() string { return "Commander mission test configuration" }

type Driver struct {
	t           testing.TB
	endpoint    string
	credentials host.BasicCredentials
	client      *http.Client
	timeout     time.Duration
	poll        time.Duration
	maxArtifact int64
}

func (*Driver) String() string   { return "Commander mission test driver" }
func (*Driver) GoString() string { return "Commander mission test driver" }

// Connect configures a driver for a test-owned stack. It does not start services.
func Connect(t testing.TB, config Config) *Driver {
	t.Helper()
	requireValidConfig(t, config)
	config = withConfigDefaults(config)
	client := newHTTPClient(config.HTTPClient)
	return &Driver{
		t: t, endpoint: strings.TrimRight(config.URL, "/"), credentials: config.Credentials,
		client: &client, timeout: config.Timeout, poll: config.PollInterval, maxArtifact: config.MaxArtifactBytes,
	}
}

// requireValidConfig fails the test for an unusable endpoint, credentials or limits.
func requireValidConfig(t testing.TB, config Config) {
	t.Helper()
	requireValidURL(t, config.URL)
	if config.Credentials.Validate() != nil {
		t.Fatal("missiontest: API username and password must be set and valid")
	}
	if config.Timeout < 0 || config.PollInterval < 0 || config.MaxArtifactBytes < 0 || config.MaxArtifactBytes == 1<<63-1 {
		t.Fatal("missiontest: timeouts, polling interval and artifact limit must be positive or omitted")
	}
}

func withConfigDefaults(config Config) Config {
	if config.Timeout == 0 {
		config.Timeout = 2 * time.Minute
	}
	if config.PollInterval == 0 {
		config.PollInterval = 100 * time.Millisecond
	}
	if config.MaxArtifactBytes == 0 {
		config.MaxArtifactBytes = 32 << 20
	}
	return config
}

// newHTTPClient copies the caller's client so redirects can be disabled without mutating it.
func newHTTPClient(custom *http.Client) http.Client {
	client := http.Client{}
	if custom != nil {
		client = *custom
	}
	if client.Timeout <= 0 {
		client.Timeout = 10 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}

func requireValidURL(t testing.TB, rawURL string) {
	t.Helper()
	endpoint, err := url.Parse(rawURL)
	if err != nil || endpoint == nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" ||
		endpoint.ForceQuery || endpoint.Fragment != "" || strings.Contains(rawURL, "#") || endpoint.Opaque != "" {
		t.Fatal("missiontest: URL must use HTTP or HTTPS without credentials, a query or a fragment")
	}
}
