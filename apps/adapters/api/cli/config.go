package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/defos-ai/commander/apps/adapters/api"
	"github.com/defos-ai/commander/framework/crypto"
	"github.com/defos-ai/commander/framework/host"
)

const defaultAllowedOrigins = "http://localhost:4275,http://127.0.0.1:4275"

type config struct {
	busURL        string
	storageURL    string
	databaseURL   string
	listenAddress string
	security      api.SecurityConfig
	deployment    api.DeploymentConfig
	swagger       bool
	logLevel      string
	logFormat     string
	secretCipher  *crypto.SecretCipher
}

func parseConfig(args []string, output io.Writer, options Options) (config, error) {
	var result config
	var allowedHosts, allowedOrigins, trustedProxies, proxyHeaders string
	flags := flag.NewFlagSet("commander-api", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.StringVar(&result.listenAddress, "listen-address", "", "HTTP host:port (API_LISTEN_ADDRESS, then 0.0.0.0:$PORT, then 127.0.0.1:4274)")
	flags.StringVar(&result.deployment.Runtime, "runtime", "", "Deployment runtime: native, docker or docker-compose (API_RUNTIME; default native)")
	flags.StringVar(&result.busURL, "bus-url", "", "Message broker connection (BUS_URL; default ./state/bus)")
	flags.StringVar(&result.storageURL, "storage-url", "", "Artifact file and report storage (STORAGE_URL; default ./state/storage)")
	flags.StringVar(&result.databaseURL, "database-url", "", "Database connection (DATABASE_URL; default ./state/database)")
	flags.StringVar(&result.logLevel, "log-level", "", "Logging level: debug, info, warn, error (LOG_LEVEL; default info)")
	flags.StringVar(&result.logFormat, "log-format", "", "Logging format: text or json (LOG_FORMAT; default json)")
	flags.StringVar(&allowedHosts, "allowed-hosts", "", "Comma-separated HTTP hostnames/IPs without ports (API_ALLOWED_HOSTS; default localhost,127.0.0.1,::1)")
	flags.StringVar(&allowedOrigins, "allowed-origins", "", "Comma-separated browser origins (API_ALLOWED_ORIGINS; default "+defaultAllowedOrigins+")")
	flags.StringVar(&trustedProxies, "trusted-proxies", "", "Comma-separated proxy IPs/CIDRs (API_TRUSTED_PROXIES; default none)")
	flags.StringVar(&proxyHeaders, "proxy-headers", "", "Trusted proxy headers: none, forwarded, x-forwarded, x-forwarded-proto (API_PROXY_HEADERS; default none)")
	flags.BoolVar(&result.swagger, "swagger", false, "Enable authenticated Swagger UI and OpenAPI document (API_SWAGGER_ENABLED; default false)")
	flags.Usage = func() {
		fmt.Fprintln(output, "Usage: commander-api [flags]")
		fmt.Fprintln(output, "Commander catalogs, operation commands and optional secret management; Swagger at /docs/.")
		fmt.Fprintln(output, "API_USERNAME and API_PASSWORD must be supplied through the environment.")
		fmt.Fprintln(output, "Set SECRETS_ENCRYPTION_KEY to enable encrypted secret management.")
		fmt.Fprintln(output, "Use 'commander-api credentials' to display configured credentials locally.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}
	if flags.NArg() != 0 {
		return config{}, errors.New("unexpected positional arguments")
	}
	provided := make(map[string]bool)
	flags.Visit(func(value *flag.Flag) { provided[value.Name] = true })
	if !provided["swagger"] {
		var err error
		result.swagger, err = strconv.ParseBool(host.Value("", false, "API_SWAGGER_ENABLED", "false"))
		if err != nil {
			return config{}, errors.New("API_SWAGGER_ENABLED must be a boolean")
		}
	}
	result.busURL = host.Value(result.busURL, provided["bus-url"], "BUS_URL", filepath.Join("state", "bus"))
	result.deployment.Runtime = host.Value(result.deployment.Runtime, provided["runtime"], "API_RUNTIME", "native")
	result.storageURL = host.Value(result.storageURL, provided["storage-url"], "STORAGE_URL", filepath.Join("state", "storage"))
	result.databaseURL = host.Value(result.databaseURL, provided["database-url"], "DATABASE_URL", filepath.Join("state", "database"))
	result.logLevel = host.Value(result.logLevel, provided["log-level"], "LOG_LEVEL", "info")
	result.logFormat = host.Value(result.logFormat, provided["log-format"], "LOG_FORMAT", "json")
	listenAddress, err := resolveListenAddress(result.listenAddress, provided["listen-address"])
	if err != nil {
		return config{}, err
	}
	result.listenAddress = listenAddress
	credentials, err := resolveCredentials(options.Credentials)
	if err != nil {
		return config{}, err
	}
	result.security = api.SecurityConfig{
		Username: credentials.Username, Password: credentials.Password,
		AllowedHosts:   splitList(host.Value(allowedHosts, provided["allowed-hosts"], "API_ALLOWED_HOSTS", "localhost,127.0.0.1,::1")),
		AllowedOrigins: splitList(host.Value(allowedOrigins, provided["allowed-origins"], "API_ALLOWED_ORIGINS", defaultAllowedOrigins)),
		TrustedProxies: splitList(host.Value(trustedProxies, provided["trusted-proxies"], "API_TRUSTED_PROXIES", "")),
		ProxyHeaders:   host.Value(proxyHeaders, provided["proxy-headers"], "API_PROXY_HEADERS", "none"),
	}
	if err := result.security.Validate(); err != nil {
		return config{}, err
	}
	result.secretCipher, err = resolveSecretCipher(options.SecretCipher)
	if err != nil {
		return config{}, err
	}
	if _, err := host.NewLogger(output, result.logLevel, result.logFormat); err != nil {
		return config{}, err
	}
	return result, nil
}

// resolveListenAddress applies API_LISTEN_ADDRESS, then PORT, then the local
// default; an explicitly empty flag skips both fallbacks and fails validation.
func resolveListenAddress(flagValue string, provided bool) (string, error) {
	address := host.Value(flagValue, provided, "API_LISTEN_ADDRESS", "")
	if address == "" && !provided {
		address = "127.0.0.1:4274"
		if port, present := os.LookupEnv("PORT"); present {
			if !validPort(port, false) {
				return "", errors.New("PORT must be an integer between 1 and 65535")
			}
			address = net.JoinHostPort("0.0.0.0", port)
		}
	}
	if err := validateListenAddress(address); err != nil {
		return "", err
	}
	return address, nil
}

// resolveSecretCipher prefers an injected cipher over SECRETS_ENCRYPTION_KEY;
// nil leaves secret management disabled.
func resolveSecretCipher(injected *crypto.SecretCipher) (*crypto.SecretCipher, error) {
	cipher := injected
	if cipher == nil {
		if key := os.Getenv("SECRETS_ENCRYPTION_KEY"); key != "" {
			var err error
			cipher, err = crypto.NewSecretCipher(key)
			if err != nil {
				return nil, fmt.Errorf("SECRETS_ENCRYPTION_KEY: %w", err)
			}
		}
	}
	if cipher != nil {
		if err := cipher.Validate(); err != nil {
			return nil, fmt.Errorf("secret cipher: %w", err)
		}
	}
	return cipher, nil
}

func splitList(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	values := strings.Split(value, ",")
	for i := range values {
		values[i] = strings.TrimSpace(values[i])
	}
	return values
}

func validateListenAddress(value string) error {
	hostname, port, err := net.SplitHostPort(value)
	if err != nil || !validPort(port, true) || strings.ContainsAny(hostname, "/@?#") || strings.ContainsFunc(hostname, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return errors.New("listen-address must be a host:port address with a port between 0 and 65535")
	}
	return nil
}

func validPort(value string, allowZero bool) bool {
	if value == "" || strings.ContainsFunc(value, func(r rune) bool { return r < '0' || r > '9' }) {
		return false
	}
	port, err := strconv.Atoi(value)
	return err == nil && port <= 65535 && (port > 0 || allowZero)
}
