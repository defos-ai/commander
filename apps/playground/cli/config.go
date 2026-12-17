package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/defos-ai/commander/apps/admin/client"
	"github.com/defos-ai/commander/apps/playground/internal/llm"
	"github.com/defos-ai/commander/apps/playground/internal/local"
	"github.com/defos-ai/commander/apps/playground/internal/ui"
	"github.com/defos-ai/commander/framework/host"
)

type config struct {
	ui.Config
	Headless        bool
	Temporary       bool
	StateDir        string
	adminOverride   string
	provided        map[string]bool
	localConnection bool
	localMCPURL     string
	localAdminURL   string
	savedRemote     bool
}

func (c *config) configureLocalSession(session *local.Session) {
	c.MCP = ui.Connection[host.BearerCredentials]{
		URL:         session.MCPURL,
		Credentials: session.MCPCredentials,
	}
	c.API = ui.Connection[host.BasicCredentials]{
		URL:         session.APIURL,
		Credentials: session.APICredentials,
	}
	c.LocalAgentCount = session.AgentCount
	c.Notices = session.Notices
	if c.Debug {
		note := "Local host logs: " + session.Directory + "/hosts.log"
		if c.Temporary {
			note += " (removed on exit)"
		}
		c.Notices = append(c.Notices, note)
	}
	c.configureLocalAdmin(session)
}

func configuration(args []string, stderr io.Writer) (config, error) {
	var c config
	flags := c.flagSet(stderr)
	if err := flags.Parse(args); err != nil {
		return c, err
	}
	if flags.NArg() != 0 {
		return c, errors.New("unexpected positional arguments; run commander --help")
	}
	if c.Headless && !c.AllInOne {
		return c, errors.New("--headless requires --all-in-one")
	}
	c.provided = make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { c.provided[f.Name] = true })
	if err := c.checkAllInOneFlags(); err != nil {
		return c, err
	}
	if err := c.applyTemporaryEnvironment(); err != nil {
		return c, err
	}
	if c.Headless {
		return c, nil
	}
	if err := c.configureAdminURL(); err != nil {
		return c, err
	}
	if err := c.applyDebugEnvironment(); err != nil {
		return c, err
	}
	if err := c.configureProvider(); err != nil {
		return c, err
	}
	if !c.AllInOne {
		if err := c.configureRemote(); err != nil {
			return c, err
		}
	}
	if c.BaseURL != "" {
		if err := llm.ValidateURL(c.BaseURL); err != nil {
			return c, fmt.Errorf("base-url: %w", err)
		}
	}
	return c, nil
}

func (c *config) flagSet(stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet("commander", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&c.MCP.URL, "mcp-url", env("COMMANDER_MCP_URL", "http://localhost:4273/mcp"), "Commander MCP endpoint (COMMANDER_MCP_URL)")
	flags.StringVar(&c.API.URL, "api-url", env("COMMANDER_API_URL", ""), "Commander API URL for Admin commands and agent secrets; omitted asks when needed (COMMANDER_API_URL)")
	flags.BoolVar(&c.AllInOne, "all-in-one", false, "Start local MCP, API, Admin UI, controller and spawner with saved state")
	flags.BoolVar(&c.Headless, "headless", false, "Run all-in-one hosts in the foreground without Playground")
	flags.BoolVar(&c.Temporary, "temporary", false, "Keep Playground state in memory; remove all-in-one state on exit (COMMANDER_TEMPORARY)")
	flags.StringVar(&c.StateDir, "state-dir", env("COMMANDER_STATE_DIR", ""), "Playground state directory; defaults to ~/.commander (COMMANDER_STATE_DIR)")
	flags.StringVar(&c.AdminURL, "admin-url", env("COMMANDER_ADMIN_URL", ""), "Admin UI browser address; defaults to http://localhost:4275 or the native all-in-one address (COMMANDER_ADMIN_URL)")
	flags.StringVar(&c.Provider, "provider", env("COMMANDER_LLM_PROVIDER", ""), "Skip provider selection: openai, anthropic, gemini, xai, deepseek, other (COMMANDER_LLM_PROVIDER)")
	flags.StringVar(&c.Model, "model", env("COMMANDER_LLM_MODEL", ""), "Model name; omitted asks interactively (COMMANDER_LLM_MODEL)")
	flags.StringVar(&c.BaseURL, "base-url", env("COMMANDER_LLM_BASE_URL", ""), "Override the model API base URL (COMMANDER_LLM_BASE_URL)")
	flags.BoolVar(&c.Debug, "debug", false, "Show redacted model API error details (COMMANDER_DEBUG)")
	flags.BoolVar(&c.NoColor, "no-color", os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb", "Disable corporate colors (NO_COLOR)")
	flags.Usage = func() {
		fmt.Fprint(stderr, "Usage: commander [flags]\n\nChat with a model and run missions through Commander MCP.\nUse --all-in-one for a local session, or connect to docker compose up --build -d.\nAdd --headless to --all-in-one to run hosts without Playground.\n\nIn chat: /help for essential commands and a link to the full documentation.\nAnswer questions with arrow keys and Enter, or type your answer.\n\n")
		fmt.Fprintln(stderr, "Paste the MCP token when prompted, or set COMMANDER_MCP_TOKEN. Use /credentials inside all-in-one Playground. commander credentials api|mcp [--raw] reads credentials from the current environment or the running all-in-one container.")
		fmt.Fprintln(stderr, "commander status [--json] [--state-dir directory] reports the running local instance without credentials.")
		fmt.Fprintln(stderr, "commander start starts persistent local hosts and Admin UI in the background; commander stop stops them after cleanup.")
		fmt.Fprintln(stderr, "commander setup [--json] describes and verifies the MCP connection for your coding agent.")
		flags.PrintDefaults()
	}
	return flags
}

func (c *config) checkAllInOneFlags() error {
	if c.AllInOne && c.provided["mcp-url"] {
		return errors.New("--all-in-one starts its own MCP; omit --mcp-url to use it")
	}
	if c.AllInOne && c.provided["api-url"] {
		return errors.New("--all-in-one starts its own API; omit --api-url to use it")
	}
	return nil
}

func (c *config) applyTemporaryEnvironment() error {
	if value := env("COMMANDER_TEMPORARY", ""); !c.provided["temporary"] && value != "" {
		var err error
		c.Temporary, err = strconv.ParseBool(value)
		if err != nil {
			return errors.New("COMMANDER_TEMPORARY must be a boolean (true or false)")
		}
	}
	return nil
}

func (c *config) configureAdminURL() error {
	c.adminOverride = c.AdminURL
	if !c.AllInOne && c.AdminURL == "" {
		c.AdminURL = defaultAdminURL
	}
	if c.AdminURL != "" {
		if err := validateAdminURL(c.AdminURL); err != nil {
			return err
		}
	}
	c.AdminHint = "Set --admin-url or COMMANDER_ADMIN_URL to your Admin UI's browser address."
	return nil
}

func (c *config) applyDebugEnvironment() error {
	if value := env("COMMANDER_DEBUG", ""); !c.provided["debug"] && value != "" {
		var err error
		c.Debug, err = strconv.ParseBool(value)
		if err != nil {
			return errors.New("COMMANDER_DEBUG must be a boolean (true or false)")
		}
	}
	return nil
}

// configureProvider normalizes the provider and collects the first nonempty
// key environment variable of every preset.
func (c *config) configureProvider() error {
	c.Provider = strings.ToLower(strings.TrimSpace(c.Provider))
	known := c.Provider == ""
	c.Keys = map[string]string{}
	for _, preset := range llm.Presets() {
		if preset.ID == c.Provider {
			known = true
		}
		for _, name := range preset.KeyEnv {
			if key := strings.TrimSpace(os.Getenv(name)); key != "" {
				c.Keys[preset.ID] = key
				break
			}
		}
	}
	if !known {
		return errors.New("unknown provider; run commander --help")
	}
	return nil
}

func (c *config) configureRemote() error {
	username := env("COMMANDER_API_USERNAME", "commander")
	if username == "" {
		username = "commander"
	}
	c.API.Credentials = host.BasicCredentials{Username: username, Password: os.Getenv("COMMANDER_API_PASSWORD")}
	if c.API.URL != "" {
		if err := client.ValidateURL(c.API.URL); err != nil {
			return fmt.Errorf("api-url: %w", err)
		}
	}
	c.MCP.Credentials.Token = os.Getenv("COMMANDER_MCP_TOKEN")
	if c.MCP.Credentials.Token != "" {
		if err := c.MCP.Credentials.Validate(); err != nil {
			return fmt.Errorf("COMMANDER_MCP_TOKEN: %w", err)
		}
	}
	if err := llm.ValidateURL(c.MCP.URL); err != nil {
		return fmt.Errorf("mcp-url: %w", err)
	}
	return nil
}

func env(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}
