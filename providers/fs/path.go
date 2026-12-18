package fs

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// FilesystemPath accepts a local path, ~/path, or a file:/// or fs:/// URI.
// URI paths must be absolute, with no remote host, credentials, query or fragment.
// The returned absolute path is not created by this function.
func FilesystemPath(connection string) (string, error) {
	if strings.TrimSpace(connection) == "" {
		return "", errors.New("connection must not be blank")
	}
	path := connection
	if filepath.VolumeName(connection) == "" && strings.Contains(connection, ":") {
		var err error
		path, err = uriPath(connection)
		if err != nil {
			return "", err
		}
	}
	path, err := expandHome(path)
	if err != nil {
		return "", err
	}
	if strings.ContainsRune(path, 0) {
		return "", errors.New("filesystem path must not contain a NUL byte")
	}
	return filepath.Abs(path)
}

// uriPath returns the local path of a file:// or fs:// URI. A connection that
// parses without a scheme is returned unchanged.
func uriPath(connection string) (string, error) {
	u, err := url.Parse(connection)
	if err != nil {
		return "", errors.New("invalid storage connection URI")
	}
	if u.Scheme == "" {
		return connection, nil
	}
	if u.Scheme != "file" && u.Scheme != "fs" {
		return "", fmt.Errorf("unsupported storage provider %q; use a filesystem path, file:///path, or fs:///path", u.Scheme)
	}
	if u.User != nil || (u.Host != "" && u.Host != "localhost") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("filesystem URI must have a local absolute path without credentials, query or fragment")
	}
	if !filepath.IsAbs(u.Path) {
		return "", errors.New("filesystem URI path must be absolute")
	}
	return u.Path, nil
}

// expandHome resolves ~ and ~/path against the current user's home directory.
func expandHome(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		return filepath.Join(homeDir, strings.TrimPrefix(path, "~")), nil
	}
	if strings.HasPrefix(path, "~") {
		return "", errors.New("only the current user's ~/ home directory syntax is supported")
	}
	return path, nil
}
