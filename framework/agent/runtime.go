package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/defos-ai/commander/framework/agent/action"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
)

// Runtime supplies controller services to one action execution started by Work.
// Bind receives that execution's fresh command ID.
// Serve uses its own bus runtime; callers cannot impersonate the controller.
type Runtime interface {
	Bind(ctx context.Context, execution action.Execution, definition actionmodel.Action) (Services, error)
}

// SecretSource is implemented by runtimes whose secrets do not depend on one
// execution, so Describe and DiscoverActions can report readiness with them.
type SecretSource interface {
	LocalSecrets() action.SecretProvider
}

// Services are bound to one execution. Nil providers leave their capability
// unavailable. Close, when set, runs once after the action returns.
type Services struct {
	Secrets     action.SecretProvider
	Questions   action.QuestionProvider
	Logs        action.LogProvider
	Checkpoints action.CheckpointProvider
	Outbound    action.OutboundProvider
	SharedData  action.SharedDataProvider
	Close       func()
}

// LocalRuntime supplies fixed providers to every execution, for development and
// tests without a controller. The zero value leaves every capability unavailable.
// The providers are shared across Work calls; key per-execution state, such as
// checkpoints and logs, by action.ExecutionFromContext(ctx).CommandID, which
// is fresh for each call.
type LocalRuntime struct {
	Secrets     action.SecretProvider
	Questions   action.QuestionProvider
	Logs        action.LogProvider
	Checkpoints action.CheckpointProvider
	Outbound    action.OutboundProvider
	SharedData  action.SharedDataProvider
}

func (r LocalRuntime) LocalSecrets() action.SecretProvider { return r.Secrets }

func (r LocalRuntime) Bind(context.Context, action.Execution, actionmodel.Action) (Services, error) {
	return Services{Secrets: r.Secrets, Questions: r.Questions, Logs: r.Logs,
		Checkpoints: r.Checkpoints, Outbound: r.Outbound, SharedData: r.SharedData}, nil
}

// localSecrets mirrors scopedSecrets: reads are limited to declared names, while
// requests accept any valid name, as the controller exchange does.
type localSecrets struct {
	provider action.SecretProvider
	names    []string
}

func (s localSecrets) Secret(name string) ([]byte, error) {
	if !slices.Contains(s.names, name) {
		return nil, action.ErrSecretUnavailable
	}
	return s.provider.Secret(name)
}

func (s localSecrets) RequestSecretWithOptions(ctx context.Context, name string, options action.SecretRequestOptions) ([]byte, error) {
	if requester, ok := s.provider.(action.SecretOptionsRequester); ok {
		return requester.RequestSecretWithOptions(ctx, name, options)
	}
	if requester, ok := s.provider.(action.SecretRequester); ok && options.Default == nil &&
		(options.Type == "" || options.Type == action.SecretReusable) {
		return requester.RequestSecret(ctx, name)
	}
	value, err := s.provider.Secret(name)
	if err != nil && options.Default != nil && options.Type != action.SecretTransient {
		clear(value)
		return bytes.Clone(options.Default), nil
	}
	return value, err
}

// runtimeSecrets returns the first runtime's execution-independent secrets.
func runtimeSecrets(runtime []Runtime) action.SecretProvider {
	if len(runtime) == 0 {
		return nil
	}
	if source, ok := runtime[0].(SecretSource); ok {
		return source.LocalSecrets()
	}
	return nil
}

// localSecretAvailable reads a value only to test presence and clears it.
func localSecretAvailable(provider action.SecretProvider, name string) bool {
	value, err := provider.Secret(name)
	clear(value)
	return err == nil
}

// missingLocalSecrets names declared secrets the provider cannot supply.
func missingLocalSecrets(provider action.SecretProvider, names []string) error {
	var missing []string
	for _, name := range names {
		if !localSecretAvailable(provider, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", action.ErrSecretUnavailable, strings.Join(missing, ", "))
}

// bindLocal binds a caller-supplied runtime for standalone work. The returned
// close function is idempotent; server work and a nil runtime bind nothing.
func bindLocal(ctx context.Context, runtime Runtime, execution action.Execution, definition actionmodel.Action) (Services, func(), error) {
	if runtime == nil {
		return Services{}, func() {}, nil
	}
	services, err := runtime.Bind(ctx, execution, definition)
	var once sync.Once
	closeServices := func() {
		if services.Close != nil {
			once.Do(services.Close)
		}
	}
	if err != nil {
		closeServices()
		return Services{}, func() {}, errors.Join(errors.New("bind local runtime"), err)
	}
	return services, closeServices, nil
}

// localSecretContext replaces controller-delivered secrets when the runtime
// supplies its own, keeping reads limited to the action's declared names.
func (a *Agent) localSecretContext(ctx context.Context, description actionmodel.Action, waits *workSecretWaits, secrets action.SecretProvider) context.Context {
	if secrets == nil {
		return a.secretContext(ctx, description, waits)
	}
	return action.WithSecrets(ctx, localSecrets{provider: secrets, names: slices.Clone(description.RequiredSecrets)})
}

// checkReady uses local secrets, when supplied, in place of controller-delivered
// ones; discovery readiness still applies.
func checkReady(t action.Executor, description actionmodel.Action, secrets action.SecretProvider) error {
	if secrets == nil {
		if description.Status != action.Ready {
			return fmt.Errorf("action %q is not ready; run discovery first", description.Name)
		}
		return nil
	}
	definition := t.Action()
	if definition.Status != action.Ready {
		return fmt.Errorf("action %q is not ready; run discovery first", definition.Name)
	}
	if err := missingLocalSecrets(secrets, definition.RequiredSecrets); err != nil {
		return fmt.Errorf("action %q: %w", definition.Name, err)
	}
	return nil
}
