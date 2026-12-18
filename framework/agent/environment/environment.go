package environment

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
)

type DiscoveryScope = agentmodel.DiscoveryScope

type Result struct {
	ReturnCode int    `json:"return_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
}

type Environment interface {
	LookupEnv(string) (string, bool)
	FindExecutable(context.Context, string, *DiscoveryScope) (string, error)
	Run(context.Context, []string) (Result, error)
}

// Local runs argument vectors directly in the agent's own process environment.
// Configuration must be set before concurrent use. It does not invoke a shell.
type Local struct {
	SearchPaths      []string
	WorkingDirectory string
}

// LookupEnv reads deployment configuration without exposing it in agent metadata.
func (*Local) LookupEnv(name string) (string, bool) { return os.LookupEnv(name) }

func (local *Local) FindExecutable(ctx context.Context, name string, scope *DiscoveryScope) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\\`) {
		return "", errors.New("executable name must be a filename")
	}
	for _, directory := range local.searchPaths(scope) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if directory == "" {
			continue
		}
		directory, err := local.absoluteDirectory(directory)
		if err != nil {
			return "", err
		}
		candidate, ok := executableCandidate(directory, name)
		if !ok {
			continue
		}
		if scope != nil && scope.Paths != nil {
			if candidate, ok = resolveWithin(directory, candidate); !ok {
				continue
			}
		}
		return candidate, nil
	}
	return "", nil
}

// searchPaths prefers non-nil scope paths, then configured paths, then PATH.
func (local *Local) searchPaths(scope *DiscoveryScope) []string {
	paths := local.SearchPaths
	if scope != nil && scope.Paths != nil {
		paths = scope.Paths
	}
	if paths == nil {
		paths = filepath.SplitList(os.Getenv("PATH"))
	}
	return paths
}

// absoluteDirectory resolves relative search directories against the
// configured working directory, or the process directory when unset.
func (local *Local) absoluteDirectory(directory string) (string, error) {
	if !filepath.IsAbs(directory) && local.WorkingDirectory != "" {
		directory = filepath.Join(local.WorkingDirectory, directory)
	}
	return filepath.Abs(directory)
}

// executableCandidate reports the path of name in directory when it is a
// regular file that is executable on this platform.
func executableCandidate(directory, name string) (string, bool) {
	candidate := filepath.Join(directory, name)
	if runtime.GOOS == "windows" {
		var err error
		candidate, err = exec.LookPath(candidate)
		if err != nil {
			return "", false
		}
	}
	info, err := os.Stat(candidate)
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0) {
		return "", false
	}
	return candidate, true
}

// resolveWithin resolves candidate's symlinks and reports it only when the
// result stays inside the resolved directory.
func resolveWithin(directory, candidate string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", false
	}
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", false
	}
	relative, err := filepath.Rel(root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", false
	}
	return resolved, true
}

func (local *Local) Run(ctx context.Context, argv []string) (Result, error) {
	if len(argv) == 0 || argv[0] == "" {
		return Result{}, errors.New("argv must contain an executable")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Dir = local.WorkingDirectory
	command.WaitDelay = time.Second
	configureCommand(command)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	result := Result{Stdout: stdout.String(), Stderr: stderr.String()}
	if command.ProcessState != nil {
		result.ReturnCode = command.ProcessState.ExitCode()
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		return result, nil
	}
	return result, err
}
