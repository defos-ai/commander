package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	spawner "github.com/defos-ai/commander/apps/agents/spawner"
	"github.com/defos-ai/commander/apps/agents/spawner/runtimes/docker"
	"github.com/defos-ai/commander/apps/agents/spawner/runtimes/kubernetes"
	"github.com/defos-ai/commander/framework/agent"
	"github.com/defos-ai/commander/framework/host"
	"github.com/defos-ai/commander/framework/id"
)

type config struct {
	actionNames         []string
	agentID             string
	busURL              string
	storageURL          string
	stateDir            string
	runtime             string
	dockerNetwork       string
	kubernetesPod       kubernetes.Config
	registrationTimeout time.Duration
	logLevel            string
	logFormat           string
	heartbeatInterval   time.Duration
	secrets             *agent.SecretConfig
}

// flagValues holds string flags whose effective value depends on whether the
// flag was provided, so explicit empty values can override the environment.
type flagValues struct {
	actionNames   string
	agentIDSuffix string
	busURL        string
	storageURL    string
	provided      map[string]bool
}

func parseConfig(args []string, stderr io.Writer, options Options) (config, error) {
	knownActions := spawner.ActionNames()
	availableActions := strings.Join(knownActions, ",")
	result, values, err := parseFlags(args, stderr, availableActions)
	if err != nil {
		return config{}, err
	}
	result.busURL = host.Value(values.busURL, values.provided["bus-url"], "BUS_URL", filepath.Join("state", "bus"))
	result.storageURL = host.Value(values.storageURL, values.provided["storage-url"], "STORAGE_URL", filepath.Join("state", "storage"))
	if err := configureRuntime(&result, values.provided, options); err != nil {
		return config{}, err
	}
	if err := configureHost(&result, values.provided); err != nil {
		return config{}, err
	}
	if err := configureAgent(&result, values, knownActions, availableActions); err != nil {
		return config{}, err
	}
	if err := configureConnections(&result); err != nil {
		return config{}, err
	}
	result.secrets = &agent.SecretConfig{}
	return result, nil
}

func parseFlags(args []string, stderr io.Writer, availableActions string) (config, flagValues, error) {
	var result config
	var values flagValues
	flags := flag.NewFlagSet(serviceName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&values.agentIDSuffix, "agent-id-suffix", "", "8 lowercase hex characters; overrides COMMANDER_AGENT_ID_SUFFIX; empty generates a fresh ID")
	flags.StringVar(&values.actionNames, "actions", "", "Comma-separated action names; omitted uses the agent type's catalog, explicit empty exposes no actions; available: "+availableActions)
	flags.StringVar(&values.busURL, "bus-url", "", "Message broker URL or filesystem path; overrides BUS_URL; defaults to ./state/bus")
	flags.StringVar(&values.storageURL, "storage-url", "", "Artifact storage URL or filesystem path; overrides STORAGE_URL; defaults to ./state/storage")
	flags.DurationVar(&result.registrationTimeout, "registration-timeout", 30*time.Second, "Maximum wait for each spawned agent to register; Docker and Kubernetes default to 45s to allow the next heartbeat")
	flags.StringVar(&result.logLevel, "log-level", "info", "Log level: debug, info, warn, error; overrides LOG_LEVEL")
	flags.StringVar(&result.logFormat, "log-format", "json", "Log format: json or text; overrides LOG_FORMAT; logs are written to stderr")
	flags.DurationVar(&result.heartbeatInterval, "heartbeat-interval", agent.DefaultHeartbeatInterval, "Heartbeat interval; zero disables heartbeats and prevents a later controller from discovering this agent")
	flags.Usage = func() {
		fmt.Fprintf(stderr, "Usage: %s [flags]\n", serviceName)
		fmt.Fprintln(stderr, "Run a spawner agent and launch agent packages on the same bus and artifact storage.")
		fmt.Fprintln(stderr, "A fresh agent ID is created unless an agent ID suffix is supplied.")
		fmt.Fprintln(stderr, "Install agent packages through the install-agent mission in Playground or MCP.")
		fmt.Fprintln(stderr, "Provide managed credentials through Playground or Admin.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return config{}, flagValues{}, err
	}
	if flags.NArg() != 0 {
		return config{}, flagValues{}, errors.New("unexpected positional argument; use --help for available flags")
	}
	values.provided = make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { values.provided[f.Name] = true })
	return result, values, nil
}

func configureRuntime(result *config, provided map[string]bool, options Options) error {
	result.runtime = host.Value("", false, "SPAWNER_RUNTIME", "native")
	if options.Runtime != "" {
		result.runtime = options.Runtime
	}
	switch result.runtime {
	case "docker":
		if err := configureDockerNetwork(result); err != nil {
			return err
		}
	case "kubernetes":
		pod, err := kubernetesConfiguration()
		if err != nil {
			return err
		}
		result.kubernetesPod = pod
	case "native":
		return configureStateDir(result, options)
	default:
		return errors.New("SPAWNER_RUNTIME must be native, docker or kubernetes")
	}
	// Container runtimes wait for the next heartbeat unless a timeout was set.
	if !provided["registration-timeout"] {
		result.registrationTimeout = 45 * time.Second
	}
	return nil
}

func configureDockerNetwork(result *config) error {
	result.dockerNetwork = os.Getenv("SPAWNER_DOCKER_NETWORK")
	if strings.TrimSpace(result.dockerNetwork) == "" {
		return errors.New("SPAWNER_DOCKER_NETWORK is required for the docker runtime")
	}
	if err := docker.ValidateNetwork(result.dockerNetwork); err != nil {
		return fmt.Errorf("SPAWNER_DOCKER_NETWORK: %w", err)
	}
	return nil
}

func configureStateDir(result *config, options Options) error {
	result.stateDir = host.Value("", false, "SPAWNER_STATE_DIR", filepath.Join("state", "spawner"))
	if options.StateDir != "" {
		result.stateDir = options.StateDir
	}
	if strings.TrimSpace(result.stateDir) == "" {
		return errors.New("SPAWNER_STATE_DIR must not be blank")
	}
	return nil
}

func configureHost(result *config, provided map[string]bool) error {
	result.logLevel = host.Value(result.logLevel, provided["log-level"], "LOG_LEVEL", "info")
	result.logFormat = host.Value(result.logFormat, provided["log-format"], "LOG_FORMAT", "json")
	if _, err := host.NewLogger(io.Discard, result.logLevel, result.logFormat); err != nil {
		return err
	}
	if result.heartbeatInterval < 0 {
		return errors.New("heartbeat-interval must not be negative")
	}
	if result.registrationTimeout <= 0 {
		return errors.New("registration-timeout must be positive")
	}
	return nil
}

func configureAgent(result *config, values flagValues, knownActions []string, availableActions string) error {
	var err error
	if suffix := host.Value(values.agentIDSuffix, values.provided["agent-id-suffix"], "COMMANDER_AGENT_ID_SUFFIX", ""); suffix != "" {
		result.agentID, err = id.AgentIDFromSuffix(string(spawner.AgentType), suffix)
		if err != nil {
			return fmt.Errorf("agent-id-suffix / COMMANDER_AGENT_ID_SUFFIX: %w", err)
		}
	}
	if values.provided["actions"] {
		result.actionNames, err = parseList(values.actionNames)
		if err != nil {
			return fmt.Errorf("actions: %w", err)
		}
	}
	for _, name := range result.actionNames {
		if !slices.Contains(knownActions, name) {
			return fmt.Errorf("unknown action %q; available: %s", name, availableActions)
		}
	}
	return nil
}

func configureConnections(result *config) error {
	var err error
	result.busURL, err = normalizeConnection(result.busURL, "bus-url", "amqp", "amqps")
	if err != nil {
		return err
	}
	result.storageURL, err = normalizeConnection(result.storageURL, "storage-url", "s3")
	if err != nil {
		return err
	}
	switch result.runtime {
	case "docker":
		if scheme := connectionScheme(result.busURL); scheme != "amqp" && scheme != "amqps" {
			return errors.New("docker runtime requires an amqp or amqps bus-url reachable from spawned containers")
		}
		if connectionScheme(result.storageURL) != "s3" {
			return errors.New("docker runtime requires an s3 storage-url reachable from spawned containers")
		}
	case "kubernetes":
		return validateKubernetesProviders(result.busURL, result.storageURL)
	}
	return nil
}

func parseList(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return []string{}, nil
	}
	items := strings.Split(value, ",")
	seen := make(map[string]bool, len(items))
	for i, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, errors.New("list entries must not be empty")
		}
		if seen[item] {
			return nil, fmt.Errorf("duplicate entry %q", item)
		}
		items[i] = item
		seen[item] = true
	}
	return items, nil
}

func childEnvironment(storageURL, runtime string) map[string]string {
	var names []string
	if runtime == "native" {
		names = []string{"PATH", "SystemRoot", "WINDIR", "TMPDIR", "TEMP", "TMP", "CHROMIUM_PATH", "CHROMIUM_NO_SANDBOX"}
	}
	if connectionScheme(storageURL) == "s3" {
		names = append(names, "AWS_ENDPOINT_URL_S3", "AWS_REGION", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "S3_USE_PATH_STYLE")
	}
	environment := make(map[string]string, len(names))
	for _, name := range names {
		if value, exists := os.LookupEnv(name); exists {
			environment[name] = value
		}
	}
	return environment
}
